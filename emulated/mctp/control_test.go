// SPDX-License-Identifier: BSD-3-Clause

package mctp

import (
	"bytes"
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestControl(t *testing.T) {
	t.Run("T-EMUC-135", func(t *testing.T) {
		req := ControlRequest{Instance: 0x15, Command: CmdSetEID, Data: []byte{0x00, 0x09}}
		t.Run("request", func(t *testing.T) {
			got, err := DecodeControl([]byte{0x95, 0x01, 0x00, 0x09})
			if err != nil || !reflect.DeepEqual(got, req) {
				t.Fatalf("got %+v, %v", got, err)
			}
		})
		for _, c := range []struct {
			name string
			in   []byte
			want error
		}{
			{"a response", []byte{0x15, 0x01}, ErrFlags},
			{"a datagram", []byte{0xd5, 0x01}, ErrFlags},
			{"no command", []byte{0x95}, ErrLength},
			{"empty", nil, ErrLength},
		} {
			t.Run(c.name, func(t *testing.T) {
				got, err := DecodeControl(c.in)
				if !errors.Is(err, c.want) || !reflect.DeepEqual(got, ControlRequest{}) {
					t.Fatalf("got %+v, %v", got, err)
				}
			})
		}
		t.Run("set EID", func(t *testing.T) {
			for _, op := range []byte{0, 1} {
				if eid, err := DecodeSetEID([]byte{op, 0x09}); err != nil || eid != 9 {
					t.Fatalf("op %d: %d, %v", op, eid, err)
				}
			}
			// The bits over the operation are reserved.
			if eid, err := DecodeSetEID([]byte{0xfc, 0x09}); err != nil || eid != 9 {
				t.Fatalf("reserved bits: %d, %v", eid, err)
			}
			for _, c := range []struct {
				in   []byte
				want error
			}{
				{[]byte{0, 0x00}, ErrData}, {[]byte{0, 0xff}, ErrData}, {[]byte{2, 0x09}, ErrData}, {[]byte{3, 0x09}, ErrData},
				{[]byte{0}, ErrLength}, {[]byte{0, 9, 0}, ErrLength},
			} {
				if eid, err := DecodeSetEID(c.in); !errors.Is(err, c.want) || eid != 0 {
					t.Errorf("% x: %d, %v", c.in, eid, err)
				}
			}
		})
		t.Run("version type", func(t *testing.T) {
			if typ, err := DecodeGetVersions([]byte{0xff}); err != nil || typ != 0xff {
				t.Fatalf("%d, %v", typ, err)
			}
			if _, err := DecodeGetVersions(nil); !errors.Is(err, ErrLength) {
				t.Fatalf("err = %v", err)
			}
		})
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
	t.Run("T-EMUC-144", func(t *testing.T) {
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
	for _, s := range [][]byte{{0x95, 1, 0, 9}, {0x80, 2}, {0x81, 3}, {0x82, 4, 0xff}, {0x83, 5}, {0x15, 1},
		{0xd5, 1}, {0x95}, nil} {
		f.Add(s)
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
