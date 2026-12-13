// SPDX-License-Identifier: BSD-3-Clause

// Command probe sends one GET to a Redfish service and prints the answer, as the JSON the service sent or, with
// --text, as one Name=value line for each scalar at the top of the document. It exits 1 on any answer but 2xx.
package main

import (
	"crypto/tls"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"time"
)

const maxBody = 4 << 20

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "probe:", err)
		os.Exit(1)
	}
}

func run(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("probe", flag.ContinueOnError)
	text := fs.Bool("text", false, "print Name=value lines")
	loginFile := fs.String("login-file", "", "a JSON file holding user and password")
	url := fs.String("url", "", "the service's base URL")
	wait := fs.Duration("timeout", 30*time.Second, "how long to wait for the answer")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if rest := fs.Args(); len(rest) != 2 || rest[0] != "get" || *url == "" || *loginFile == "" {
		return errors.New("usage: probe [--text] [--timeout D] --login-file F --url U get PATH")
	}
	var login struct{ User, Password string }
	b, err := os.ReadFile(*loginFile)
	if err != nil || json.Unmarshal(b, &login) != nil {
		return errors.New("the login file cannot be read")
	}
	req, err := http.NewRequest(http.MethodGet, *url+fs.Arg(1), nil)
	if err != nil {
		return err
	}
	req.SetBasicAuth(login.User, login.Password)
	req.Header.Set("Accept", "application/json")
	//nolint:gosec // the run's own node, whose certificate is made for the run
	client := &http.Client{Timeout: *wait, Transport: &http.Transport{
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
	resp, err := client.Do(req)
	if err != nil {
		return errors.New("the request failed")
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return errors.New("the answer could not be read")
	}
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("status %d", resp.StatusCode)
	}
	if !*text {
		_, err = out.Write(body)
		return err
	}
	var doc map[string]any
	if json.Unmarshal(body, &doc) != nil {
		return errors.New("the answer is not a JSON object")
	}
	keys := make([]string, 0, len(doc))
	for k := range doc {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		switch v := doc[k].(type) {
		case string, float64, bool:
			fmt.Fprintf(out, "%s=%v\n", k, v)
		}
	}
	return nil
}
