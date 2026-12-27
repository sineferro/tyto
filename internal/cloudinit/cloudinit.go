// SPDX-License-Identifier: BSD-3-Clause

// Package cloudinit is the metadata service that a guest's cloud-init asks for its setup, in the form of OpenStack's. A caller
// gives it the machine and the directories of its seed, and leads the guest's requests to it. It knows nothing of what runs the
// guest.
//
// A guest gets what the seed holds, the machine's metadata, and the files that the user put beside the seed. It may say that it
// has finished, and that its setup succeeded or failed. Nothing of a seed, and nothing that a guest sends, reaches an error or
// the word on how the setup went.
package cloudinit

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"strings"
	"sync"
	"time"
)

// AssetTag is the chassis asset tag by which cloud-init knows a machine that has the service.
const AssetTag = "OpenStack Compute"

const (
	maxSeed = 1 << 20  // a file of the seed, which is held in memory
	maxPost = 64 << 10 // the body of a guest's post
)

// ErrNoSeed says that neither directory holds a seed, so that there is no setup to serve.
var ErrNoSeed = errors.New("no user_data or vendor_data.json")

var (
	errSize    = fmt.Errorf("larger than %d bytes", maxSeed)
	errJSON    = errors.New("not valid JSON")
	errRegular = errors.New("not a regular file in the directory")
)

// SeedError is a file of a seed that cannot be served, or a machine that has no seed, where File is empty. Its words hold nothing
// of what is in the file.
type SeedError struct {
	Machine, File string
	Err           error
}

func (e *SeedError) Error() string {
	if e.File == "" {
		return "the seed of " + e.Machine + ": " + e.Err.Error()
	}
	return "the seed of " + e.Machine + ": " + e.File + ": " + e.Err.Error()
}

func (e *SeedError) Unwrap() error { return e.Err }

// Machine is what a guest is told of the machine that it runs on.
type Machine struct {
	// ID is the instance id: cloud-init sets up a disk once for each. Where it is the system UUID that the firmware shows, later
	// boots ask nothing.
	ID    string
	Name  string
	Place map[string]json.RawMessage // by the name of the place
	MACs  []string
}

// Service serves one machine's seed to its guest. It is safe for concurrent use.
type Service struct {
	mux  http.ServeMux
	dirs [2]string

	mu   sync.Mutex
	word string
}

// The words on how a setup went.
const (
	NotAsked  = "not asked for by the guest in this run"
	Taken     = "taken by the guest, which has not said how it went"
	Finished  = "finished, and the guest has not said how it went"
	Succeeded = "succeeded"
	Failed    = "failed"
)

// New reads the seed of m from its own directory and from the shared one, which need not be there. A file of the first wins over
// one of the second. It refuses, with a *SeedError, a seed that cloud-init could not read, and one that is none (ErrNoSeed). The
// directories' files/ are read as the guest asks for them.
func New(m Machine, own, shared string) (*Service, error) {
	s := &Service{dirs: [2]string{own, shared}, word: NotAsked}
	if m.Place == nil {
		m.Place = map[string]json.RawMessage{} // a template's default filter takes hold of a name that a mapping lacks
	}
	meta, err := json.Marshal(struct {
		UUID     string                     `json:"uuid"`
		Name     string                     `json:"name"`
		Hostname string                     `json:"hostname"`
		Place    map[string]json.RawMessage `json:"place"`
		MACs     []string                   `json:"macs"`
	}{m.ID, m.Name, m.Name, m.Place, append([]string{}, m.MACs...)})
	if err != nil {
		return nil, err
	}
	served := map[string][]byte{"meta_data.json": meta}
	for _, name := range []string{"user_data", "vendor_data.json", "network_data.json"} {
		b, err := s.read(name)
		if err == nil && path.Ext(name) == ".json" && !json.Valid(b) {
			err = errJSON
		}
		switch {
		case err == nil:
			served[name] = b
		case !errors.Is(err, fs.ErrNotExist):
			return nil, &SeedError{m.Name, name, plain(err)}
		}
	}
	if served["user_data"] == nil && served["vendor_data.json"] == nil {
		return nil, &SeedError{m.Name, "", ErrNoSeed}
	}

	s.mux.HandleFunc("GET /openstack", text("latest\n"))
	s.mux.HandleFunc("GET /openstack/{$}", text("latest\n"))
	// cloud-init looks for EC2's metadata too, and asks again for seconds where it finds none.
	s.mux.HandleFunc("GET /latest/meta-data/{$}", text(""))
	s.mux.HandleFunc("GET /openstack/latest/{name}", func(w http.ResponseWriter, r *http.Request) {
		b, ok := served[r.PathValue("name")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		s.say(Taken) // by a disk that is new, too, where another was set up before
		content(w, r, bytes.NewReader(b))
	})
	s.mux.HandleFunc("GET /files/{name...}", func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")
		if !fs.ValidPath(name) {
			http.NotFound(w, r)
			return
		}
		f, err := s.open("files/" + name)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		defer f.Close()
		content(w, r, f)
	})
	for path, word := range map[string]string{"/finished": Finished, "/succeeded": Succeeded, "/failed": Failed} {
		s.mux.HandleFunc("POST "+path, s.hear(word))
	}
	return s, nil
}

// ServeHTTP answers one request of the guest.
func (s *Service) ServeHTTP(w http.ResponseWriter, r *http.Request) { s.mux.ServeHTTP(w, r) }

// Word is how the guest's setup went, one of the package's words.
func (s *Service) Word() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.word
}

// say takes a word on the setup. That it finished says nothing new of one that is known to have succeeded or failed.
func (s *Service) say(word string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if word != Finished || s.word != Succeeded && s.word != Failed {
		s.word = word
	}
}

func text(words string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) { content(w, r, strings.NewReader(words)) }
}

// content answers with all of b or the range that is asked for.
func content(w http.ResponseWriter, r *http.Request, b io.ReadSeeker) {
	w.Header().Set("Content-Type", "application/octet-stream")
	http.ServeContent(w, r, "", time.Time{}, b)
}

// hear takes a post that has come whole for word, and drops what it says beside that.
func (s *Service) hear(word string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.Copy(io.Discard, http.MaxBytesReader(w, r.Body, maxPost)); err != nil {
			http.Error(w, "the body is cut short or too long", http.StatusBadRequest)
			return
		}
		s.say(word)
	}
}

func (s *Service) read(name string) ([]byte, error) {
	f, err := s.open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxSeed+1))
	if err == nil && len(b) > maxSeed {
		err = errSize
	}
	return b, err
}

// open opens a file of the machine's own directory or, only where that has none of the name, of the shared one.
func (s *Service) open(name string) (*os.File, error) {
	for _, dir := range s.dirs {
		if f, err := openIn(dir, name); !errors.Is(err, fs.ErrNotExist) {
			return f, err
		}
	}
	return nil, fs.ErrNotExist
}

func openIn(dir, name string) (*os.File, error) {
	root, err := os.OpenRoot(dir)
	if errors.Is(err, fs.ErrNotExist) {
		if _, link := os.Lstat(dir); link == nil {
			return nil, errRegular
		}
	}
	if err != nil {
		return nil, err
	}
	defer root.Close()
	// Asked first, since to open a pipe waits for its writer.
	info, err := root.Stat(name)
	if errors.Is(err, fs.ErrNotExist) && dangles(root, name) {
		return nil, errRegular
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errRegular
	}
	return root.Open(name)
}

// dangles says whether name, which leads to nothing, does so by a link, its own or that of a directory above it.
func dangles(root *os.Root, name string) bool {
	for ; name != "."; name = path.Dir(name) {
		if _, err := root.Lstat(name); err == nil {
			_, err = root.Stat(name)
			return errors.Is(err, fs.ErrNotExist)
		}
	}
	return false
}

// plain is err in words without a path, which a link in the seed may have led to.
func plain(err error) error {
	switch {
	case errors.Is(err, errSize) || errors.Is(err, errJSON) || errors.Is(err, errRegular):
		return err
	case errors.Is(err, fs.ErrPermission):
		return errors.New("cannot be read by this user")
	}
	return errRegular
}
