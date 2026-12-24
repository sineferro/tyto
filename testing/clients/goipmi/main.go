// SPDX-License-Identifier: BSD-3-Clause

// Command goipmi prints whole IPMI over LAN exchanges as go-ipmi writes them, from fixed inputs, for the tests of
// internal/rmcp: their expected bytes then come from an implementation that shares no code with it. The output is
// committed, so that those tests need no network:
//
//	go run . >../../../internal/rmcp/testdata/goipmi.jsonl
//
// The tests of this module fail when the committed file is not what it prints, run go-ipmi's own client against a
// managed system that speaks through internal/rmcp and against view/ipmi, and a console that speaks through internal/rmcp
// against go-ipmi's own managed system. It is a module of its own so that tyto does not depend on go-ipmi.
package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"

	"github.com/bougou/go-ipmi/pkg/crypto"
	"github.com/bougou/go-ipmi/pkg/protocol"
	"github.com/bougou/go-ipmi/pkg/rmcpplus"
	"github.com/bougou/go-ipmi/pkg/types"
)

// hexBytes is bytes that JSON holds in hexadecimal.
type hexBytes []byte

func (h hexBytes) MarshalText() ([]byte, error) { return []byte(hex.EncodeToString(h)), nil }

// packet is one packet of the session, and the payload it was made from.
type packet struct {
	FromConsole bool     `json:"from_console"`
	Type        uint8    `json:"type"`
	Sequence    uint32   `json:"sequence"`
	IV          hexBytes `json:"iv"`
	Payload     hexBytes `json:"payload"`
	Datagram    hexBytes `json:"datagram"`
}

// exchange is the setup of one session, as datagrams in the order they are sent, and some packets of it.
type exchange struct {
	Suite         uint8      `json:"suite"`
	Algorithms    [3]uint8   `json:"algorithms"`
	User          string     `json:"user"`
	Password      hexBytes   `json:"password"`
	BMCKey        hexBytes   `json:"bmc_key"`
	Role          uint8      `json:"role"`
	ConsoleID     uint32     `json:"console_id"`
	SystemID      uint32     `json:"system_id"`
	ConsoleRandom hexBytes   `json:"console_random"`
	SystemRandom  hexBytes   `json:"system_random"`
	SystemGUID    hexBytes   `json:"system_guid"`
	Setup         []hexBytes `json:"setup"`
	Packets       []packet   `json:"packets"`
}

func main() {
	if err := write(os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func write(w io.Writer) error {
	enc := json.NewEncoder(w) // an exchange to a line
	for _, id := range []types.CipherSuiteID{0, 1, 2, 3, 6, 7, 8, 15, 16, 17} {
		for _, l := range []exchange{
			{User: "console-test", Password: []byte("not-a-secret"), Role: 0x14},
			{User: "sixteen-byte-usr", Password: fill("password", 20), BMCKey: fill("bmc key", 20), Role: 0x03},
			{Role: 0x12},
		} {
			e, err := run(id, l)
			if err != nil {
				return err
			}
			if err := enc.Encode(e); err != nil {
				return err
			}
		}
	}
	return nil
}

// fill is n bytes that stand for random ones, the same for the same label.
func fill(label string, n int) []byte {
	sum := sha256.Sum256([]byte(label))
	return sum[:n]
}

// run writes the exchange of a login under a cipher suite.
func run(id types.CipherSuiteID, e exchange) (exchange, error) {
	auth, integrity, crypt, ok := types.GetCipherSuiteAlgorithms(id)
	if !ok {
		return e, fmt.Errorf("no cipher suite %d", id)
	}
	label := fmt.Sprintf("%d %s ", id, e.User)
	e.Suite, e.Algorithms = uint8(id), [3]uint8{uint8(auth), uint8(integrity), uint8(crypt)}
	e.ConsoleID = binary.LittleEndian.Uint32(fill(label+"console id", 4))
	e.SystemID = binary.LittleEndian.Uint32(fill(label+"system id", 4))
	e.ConsoleRandom, e.SystemRandom = fill(label+"console random", 16), fill(label+"system random", 16)
	e.SystemGUID = fill("guid", 16)

	kuid := crypto.PadPassword20(e.Password)
	kg := kuid
	if len(e.BMCKey) > 0 {
		kg = e.BMCKey
	}
	_, k1, k2, err := crypto.DeriveSessionKeys(auth, e.ConsoleRandom, e.SystemRandom, e.Role, e.User, kg)
	if err != nil {
		return e, err
	}
	if err := e.setup(auth, integrity, crypt, kuid, kg); err != nil {
		return e, err
	}

	// Four lengths in a row give every length of integrity padding, without encryption, and sixteen every length of the
	// encryption's.
	lengths := []int{0, 1, 2, 3, 40}
	if id == types.CipherSuiteID3 && e.BMCKey == nil && e.Password != nil {
		lengths = []int{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 240}
	}
	for i, n := range lengths {
		sequence := uint32(i + 1)
		data := bytes.Repeat(fill(label+"data", 32), 8)[:n]
		req := types.IPMIRequest{ResponderAddr: protocol.BMCAddr, NetFn: types.NetFnAppRequest, RequesterAddr: 0x81,
			RequesterSequence: uint8(sequence), Command: 0x3b, CommandData: data}
		req.ComputeChecksum()
		rsp := protocol.BuildIPMIResponse(uint8(types.NetFnAppRequest), 0x3b, uint8(sequence), 0, data)
		packets := []packet{
			{FromConsole: true, Type: uint8(types.PayloadTypeIPMI), Sequence: sequence, Payload: req.Pack()},
			{Type: uint8(types.PayloadTypeIPMI), Sequence: sequence, Payload: rsp},
		}
		if i == len(lengths)-1 {
			packets = append(packets, packet{Type: uint8(types.PayloadTypeSOL), Sequence: sequence + 1,
				Payload: append([]byte{1, 0, 0, 0}, data...)})
		}
		for _, p := range packets {
			to := e.ConsoleID
			if p.FromConsole {
				to = e.SystemID
			}
			p.IV = fill(fmt.Sprint(label, "iv", p.FromConsole, p.Sequence), 16)
			if p.Datagram, err = seal(p, to, integrity, crypt, k1, k2); err != nil {
				return e, err
			}
			e.Packets = append(e.Packets, p)
		}
	}
	return e, nil
}

// setup writes the six datagrams that open the session.
func (e *exchange) setup(auth types.AuthAlg, integrity types.IntegrityAlg, crypt types.CryptAlg, kuid, kg []byte) error {
	code2, err := crypto.RAKP2AuthCode(auth, e.ConsoleID, e.SystemID, e.ConsoleRandom, e.SystemRandom, e.SystemGUID, e.Role,
		e.User, kuid)
	if err != nil {
		return err
	}
	code3, err := crypto.RAKP3AuthCode(auth, e.SystemRandom, e.ConsoleID, e.Role, e.User, kuid)
	if err != nil {
		return err
	}
	sik, err := crypto.DeriveSIK(auth, e.ConsoleRandom, e.SystemRandom, e.Role, e.User, kg)
	if err != nil {
		return err
	}
	code4, err := crypto.RAKP4ICV(auth, e.ConsoleRandom, e.SystemID, e.SystemGUID, sik)
	if err != nil {
		return err
	}
	const tag = 0x5a
	level := types.PrivilegeLevel(e.Role & 0x0f)
	a, i, c := rmcpplus.NewAlgorithmPayloads(auth, integrity, crypt)
	for _, m := range []struct {
		kind types.PayloadType
		body interface{ Pack() []byte }
	}{
		{types.PayloadTypeRmcpOpenSessionRequest, &rmcpplus.OpenSessionRequest{MessageTag: tag,
			RequestedMaximumPrivilegeLevel: level, RemoteConsoleSessionID: e.ConsoleID, AuthenticationPayload: a,
			IntegrityPayload: i, ConfidentialityPayload: c}},
		{types.PayloadTypeRmcpOpenSessionResponse, &rmcpplus.OpenSessionResponse{MessageTag: tag,
			MaximumPrivilegeLevel: uint8(level), RemoteConsoleSessionID: e.ConsoleID, ManagedSystemSessionID: e.SystemID,
			AuthenticationPayload: a, IntegrityPayload: i, ConfidentialityPayload: c}},
		{types.PayloadTypeRAKPMessage1, &rmcpplus.RAKPMessage1{MessageTag: tag + 1, ManagedSystemSessionID: e.SystemID,
			RemoteConsoleRandomNumber: [16]byte(e.ConsoleRandom), NameOnlyLookup: e.Role&0x10 != 0,
			RequestedMaximumPrivilegeLevel: level, UsernameLength: uint8(len(e.User)), Username: []byte(e.User)}},
		{types.PayloadTypeRAKPMessage2, &rmcpplus.RAKPMessage2{AuthAlg: auth, MessageTag: tag + 1,
			RemoteConsoleSessionID: e.ConsoleID, ManagedSystemRandomNumber: [16]byte(e.SystemRandom),
			ManagedSystemGUID: [16]byte(e.SystemGUID), KeyExchangeAuthenticationCode: code2}},
		{types.PayloadTypeRAKPMessage3, &rmcpplus.RAKPMessage3{MessageTag: tag + 2, ManagedSystemSessionID: e.SystemID,
			KeyExchangeAuthenticationCode: code3}},
		{types.PayloadTypeRAKPMessage4, &rmcpplus.RAKPMessage4{AuthAlg: auth, MessageTag: tag + 2,
			MgmtConsoleSessionID: e.ConsoleID, IntegrityCheckValue: code4}},
	} {
		payload := m.body.Pack()
		e.Setup = append(e.Setup, datagram(&types.SessionHeader20{PayloadType: m.kind}, payload, nil))
	}
	return nil
}

// datagram is an RMCP+ packet as go-ipmi lays it out.
func datagram(h *types.SessionHeader20, payload []byte, trailer *types.SessionTrailer) []byte {
	h.AuthType, h.PayloadLength = types.AuthTypeRMCPPlus, uint16(len(payload))
	return (&types.Rmcp{RmcpHeader: types.NewRmcpHeader(),
		Session20: &types.Session20{SessionHeader20: h, SessionPayload: payload, SessionTrailer: trailer}}).Pack()
}

// seal protects a packet of the session as go-ipmi's client does.
func seal(p packet, to uint32, integrity types.IntegrityAlg, crypt types.CryptAlg, k1, k2 []byte) ([]byte, error) {
	payload := []byte(p.Payload)
	if crypt != types.CryptAlg_None {
		var err error
		if payload, err = crypto.EncryptAESPayload(payload, k2, p.IV); err != nil {
			return nil, err
		}
	}
	h := &types.SessionHeader20{PayloadType: types.PayloadType(p.Type), SessionID: to, Sequence: p.Sequence,
		PayloadEncrypted: crypt != types.CryptAlg_None, PayloadAuthenticated: integrity != types.IntegrityAlg_None}
	if integrity == types.IntegrityAlg_None {
		return datagram(h, payload, nil), nil
	}
	const header = 12
	pad := types.IntegrityPadLen(header, len(payload))
	trailer := &types.SessionTrailer{IntegrityPAD: bytes.Repeat([]byte{0xff}, pad), PadLength: uint8(pad), NextHeader: 0x07}
	signed := datagram(h, payload, trailer)[4:] // from the session header on
	code, err := crypto.SessionIntegrityAuthCode(integrity, signed, k1, "")
	if err != nil {
		return nil, err
	}
	trailer.AuthCode = code
	return datagram(h, payload, trailer), nil
}
