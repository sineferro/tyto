// SPDX-License-Identifier: BSD-3-Clause

package mctp

import (
	"bytes"
	"errors"
	"reflect"
	"strings"
	"testing"
)

var (
	controlRequest = ControlRequest{Instance: 0x15, Command: CmdSetEID, Data: []byte{0x00, 0x09}}

	controlCases = []struct {
		name string
		in   []byte
		want ControlRequest
		err  error
	}{
		{"a request", []byte{0x95, 0x01, 0x00, 0x09}, controlRequest, nil},
		{"a response", []byte{0x15, 0x01}, ControlRequest{}, ErrFlags},
		{"a datagram", []byte{0xd5, 0x01}, ControlRequest{}, ErrFlags},
		{"no command", []byte{0x95}, ControlRequest{}, ErrLength},
		{"empty", nil, ControlRequest{}, ErrLength},
	}

	setEIDCases = []struct {
		in  []byte
		eid uint8
		err error
	}{
		{[]byte{0, 0x09}, 9, nil}, {[]byte{1, 0x09}, 9, nil},
		{[]byte{0xfc, 0x09}, 9, nil}, // the bits over the operation are reserved
		{[]byte{0, 0x00}, 0, ErrData}, {[]byte{0, 0xff}, 0, ErrData}, {[]byte{2, 0x09}, 0, ErrData},
		{[]byte{3, 0x09}, 0, ErrData},
		{[]byte{0}, 0, ErrLength}, {[]byte{0, 9, 0}, 0, ErrLength},
	}

	versionTypeCases = []struct {
		in  []byte
		typ uint8
		err error
	}{
		{[]byte{0xff}, 0xff, nil}, {nil, 0, ErrLength},
	}
)

func TestControl(t *testing.T) {
	t.Run("T-EMUC-135", func(t *testing.T) {
		req := controlRequest
		for _, c := range controlCases {
			if got, err := DecodeControl(c.in); !errors.Is(err, c.err) || !reflect.DeepEqual(got, c.want) {
				t.Errorf("%s: %+v, %v", c.name, got, err)
			}
		}
		for _, c := range setEIDCases {
			if eid, err := DecodeSetEID(c.in); !errors.Is(err, c.err) || eid != c.eid {
				t.Errorf("set EID % x: %d, %v", c.in, eid, err)
			}
		}
		for _, c := range versionTypeCases {
			if typ, err := DecodeGetVersions(c.in); !errors.Is(err, c.err) || typ != c.typ {
				t.Errorf("version type % x: %d, %v", c.in, typ, err)
			}
		}
		t.Run("responses", func(t *testing.T) {
			// The base specification's versions as 1.3.3 lists them.
			versions := []uint32{0xf1f0ff00, 0xf1f1ff00, 0xf1f2ff00, 0xf1f3f300}
			for _, c := range []struct {
				name string
				got  []byte
				want []byte
			}{
				{"set EID", SetEIDData(9), []byte{0x00, 0x09, 0x00}},
				{"get EID unset", GetEIDData(0), []byte{0x00, 0x00, 0x00}},
				{"get EID", GetEIDData(9), []byte{0x09, 0x00, 0x00}},
				{"versions", VersionsData(versions...), []byte{4, 0xf1, 0xf0, 0xff, 0, 0xf1, 0xf1, 0xff, 0,
					0xf1, 0xf2, 0xff, 0, 0xf1, 0xf3, 0xf3, 0}},
				{"message types", MessageTypesData(TypePLDM), []byte{1, 1}},
				{"success", AppendControlResponse(nil, req, Success, []byte{0, 9, 0}), []byte{0x15, 0x01, 0x00, 0, 9, 0}},
				{"an error carries no data", AppendControlResponse([]byte{0}, req, InvalidData, []byte{1, 2}),
					[]byte{0, 0x15, 0x01, 0x02}},
				{"unsupported version type", AppendControlResponse(nil, req, TypeUnsupported, nil), []byte{0x15, 1, 0x80}},
				{"unsupported command", AppendControlResponse(nil, req, Unsupported, nil), []byte{0x15, 1, 0x05}},
			} {
				if !bytes.Equal(c.got, c.want) {
					t.Errorf("%s: % x, want % x", c.name, c.got, c.want)
				}
			}
		})
	})
}

func TestErrorsQuoteNothing(t *testing.T) {
	t.Run("control errors quote nothing", func(t *testing.T) {
		secret := bytes.Repeat([]byte("Zq9"), 4)
		var errs []error
		_, err := DecodeFrame(0x1d, secret)
		errs = append(errs, err)
		_, err = DecodeControl(secret)
		errs = append(errs, err)
		_, err = DecodeSetEID(secret)
		errs = append(errs, err)
		_, _, err = (&Reassembler{}).Add(pkt("e", 0, 1, secret...), start)
		errs = append(errs, err)
		for _, err := range errs {
			if err == nil || strings.Contains(err.Error(), "Zq9") || strings.ContainsAny(err.Error(), "0123456789") {
				t.Errorf("error %q", err)
			}
		}
	})
}

func FuzzMCTPControl(f *testing.F) {
	for _, c := range controlCases {
		f.Add(c.in)
	}
	for _, c := range setEIDCases {
		f.Add(append([]byte{0x80, CmdSetEID}, c.in...))
	}
	for _, c := range versionTypeCases {
		f.Add(append([]byte{0x80, CmdGetVersions}, c.in...))
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		req, err := DecodeControl(b)
		if err != nil {
			return
		}
		eid, err := DecodeSetEID(req.Data)
		if err == nil && (eid == 0 || eid == 0xff) {
			t.Fatalf("took EID %d", eid)
		}
		_, _ = DecodeGetVersions(req.Data)
		out := AppendControlResponse(nil, req, Unsupported, req.Data)
		if len(out) != 3 || out[0] != req.Instance || out[1] != req.Command {
			t.Fatalf("answer % x", out)
		}
	})
}
