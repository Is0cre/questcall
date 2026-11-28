package mesh

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
)

const (
	packetMagic0 byte = 'Q'
	packetMagic1 byte = 'C'
	packetVer    byte = 1

	msgPresencePing byte = 1
	msgPresencePong byte = 2

	msgVoiceStart byte = 10
	msgVoiceChunk byte = 11
	msgVoiceEnd   byte = 12
	msgVoiceAck   byte = 13

	msgNetplayOpen     byte = 20
	msgNetplayTCPData  byte = 21
	msgNetplayTCPClose byte = 22
	msgNetplayUDPData  byte = 23

	voiceChunkSize = 16 * 1024
)

// Presence describes how a paired handheld friend is currently reachable.
type Presence string

const (
	PresenceOffline Presence = "OFFLINE"
	PresenceLAN     Presence = "LAN"
	PresenceMesh    Presence = "MESH"
)

type presencePacket struct {
	TimestampMs int64
	Name        string
	Avatar      string
	IsLAN       bool
}

type voiceStartPacket struct {
	TransferID  [16]byte
	TotalSize   uint32
	TotalChunks uint32
	DurationSec uint16
	Ext         string
	IsGroup     bool
}

type voiceChunkPacket struct {
	TransferID [16]byte
	ChunkIndex uint32
	Data       []byte
}

type voiceEndPacket struct {
	TransferID [16]byte
	SHA256     [32]byte
}

type voiceAckPacket struct {
	TransferID [16]byte
	OK         bool
	ErrMsg     string
}

func encodeFrame(msgType byte, payload []byte) []byte {
	out := make([]byte, 4+len(payload))
	out[0] = packetMagic0
	out[1] = packetMagic1
	out[2] = packetVer
	out[3] = msgType
	copy(out[4:], payload)
	return out
}

func decodeFrame(raw []byte) (msgType byte, payload []byte, err error) {
	if len(raw) < 4 {
		return 0, nil, errors.New("short mesh frame")
	}
	if raw[0] != packetMagic0 || raw[1] != packetMagic1 || raw[2] != packetVer {
		return 0, nil, fmt.Errorf("invalid mesh frame header %x", raw[:3])
	}
	return raw[3], raw[4:], nil
}

func encodePresence(p presencePacket) []byte {
	var buf bytes.Buffer
	_ = binary.Write(&buf, binary.BigEndian, uint64(p.TimestampMs))
	writeShortString(&buf, p.Name)
	writeShortString(&buf, p.Avatar)
	if p.IsLAN {
		buf.WriteByte(1)
	} else {
		buf.WriteByte(0)
	}
	return buf.Bytes()
}

func decodePresence(data []byte) (presencePacket, error) {
	if len(data) < 8 {
		return presencePacket{}, errors.New("short presence payload")
	}
	r := bytes.NewReader(data)
	var ts uint64
	if err := binary.Read(r, binary.BigEndian, &ts); err != nil {
		return presencePacket{}, err
	}
	name, err := readShortString(r)
	if err != nil {
		return presencePacket{}, err
	}
	avatar, err := readShortString(r)
	if err != nil {
		return presencePacket{}, err
	}
	flag, err := r.ReadByte()
	if err != nil && !errors.Is(err, errors.New("EOF")) {
		flag = 0
	}
	return presencePacket{
		TimestampMs: int64(ts),
		Name:        name,
		Avatar:      avatar,
		IsLAN:       flag == 1,
	}, nil
}

func encodeVoiceStart(p voiceStartPacket) []byte {
	var buf bytes.Buffer
	buf.Write(p.TransferID[:])
	_ = binary.Write(&buf, binary.BigEndian, p.TotalSize)
	_ = binary.Write(&buf, binary.BigEndian, p.TotalChunks)
	_ = binary.Write(&buf, binary.BigEndian, p.DurationSec)
	writeShortString(&buf, p.Ext)
	if p.IsGroup {
		buf.WriteByte(1)
	}
	return buf.Bytes()
}

func decodeVoiceStart(data []byte) (voiceStartPacket, error) {
	if len(data) < 16+4+4+2+2 {
		return voiceStartPacket{}, errors.New("short voiceStart")
	}
	r := bytes.NewReader(data)
	var p voiceStartPacket
	if _, err := r.Read(p.TransferID[:]); err != nil {
		return voiceStartPacket{}, err
	}
	if err := binary.Read(r, binary.BigEndian, &p.TotalSize); err != nil {
		return voiceStartPacket{}, err
	}
	if err := binary.Read(r, binary.BigEndian, &p.TotalChunks); err != nil {
		return voiceStartPacket{}, err
	}
	if err := binary.Read(r, binary.BigEndian, &p.DurationSec); err != nil {
		return voiceStartPacket{}, err
	}
	ext, err := readShortString(r)
	if err != nil {
		return voiceStartPacket{}, err
	}
	p.Ext = ext
	if r.Len() > 0 {
		flag, err := r.ReadByte()
		if err == nil && (flag&0x01) != 0 {
			p.IsGroup = true
		}
	}
	return p, nil
}

func encodeVoiceChunk(p voiceChunkPacket) []byte {
	out := make([]byte, 16+4+len(p.Data))
	copy(out[:16], p.TransferID[:])
	binary.BigEndian.PutUint32(out[16:20], p.ChunkIndex)
	copy(out[20:], p.Data)
	return out
}

func decodeVoiceChunk(data []byte) (voiceChunkPacket, error) {
	if len(data) < 20 {
		return voiceChunkPacket{}, errors.New("short voiceChunk")
	}
	var p voiceChunkPacket
	copy(p.TransferID[:], data[:16])
	p.ChunkIndex = binary.BigEndian.Uint32(data[16:20])
	p.Data = data[20:]
	return p, nil
}

func encodeVoiceEnd(p voiceEndPacket) []byte {
	out := make([]byte, 16+32)
	copy(out[:16], p.TransferID[:])
	copy(out[16:48], p.SHA256[:])
	return out
}

func decodeVoiceEnd(data []byte) (voiceEndPacket, error) {
	if len(data) < 48 {
		return voiceEndPacket{}, errors.New("short voiceEnd")
	}
	var p voiceEndPacket
	copy(p.TransferID[:], data[:16])
	copy(p.SHA256[:], data[16:48])
	return p, nil
}

func encodeVoiceAck(p voiceAckPacket) []byte {
	var buf bytes.Buffer
	buf.Write(p.TransferID[:])
	if p.OK {
		buf.WriteByte(1)
	} else {
		buf.WriteByte(0)
	}
	writeShortString(&buf, p.ErrMsg)
	return buf.Bytes()
}

func decodeVoiceAck(data []byte) (voiceAckPacket, error) {
	if len(data) < 17 {
		return voiceAckPacket{}, errors.New("short voiceAck")
	}
	var p voiceAckPacket
	copy(p.TransferID[:], data[:16])
	p.OK = data[16] == 1
	r := bytes.NewReader(data[17:])
	if msg, err := readShortString(r); err == nil {
		p.ErrMsg = msg
	}
	return p, nil
}

func encodeConnFrame(connID uint32, data []byte) []byte {
	out := make([]byte, 4+len(data))
	binary.BigEndian.PutUint32(out[:4], connID)
	copy(out[4:], data)
	return out
}

func decodeConnFrame(raw []byte) (uint32, []byte, error) {
	if len(raw) < 4 {
		return 0, nil, errors.New("short conn frame")
	}
	return binary.BigEndian.Uint32(raw[:4]), raw[4:], nil
}

func encodeUDPFrame(port uint16, data []byte) []byte {
	out := make([]byte, 2+len(data))
	binary.BigEndian.PutUint16(out[:2], port)
	copy(out[2:], data)
	return out
}

func decodeUDPFrame(raw []byte) (uint16, []byte, error) {
	if len(raw) < 2 {
		return 0, nil, errors.New("short udp frame")
	}
	return binary.BigEndian.Uint16(raw[:2]), raw[2:], nil
}

func writeShortString(buf *bytes.Buffer, s string) {
	if len(s) > 4096 {
		s = s[:4096]
	}
	_ = binary.Write(buf, binary.BigEndian, uint16(len(s)))
	buf.WriteString(s)
}

func readShortString(r *bytes.Reader) (string, error) {
	var n uint16
	if err := binary.Read(r, binary.BigEndian, &n); err != nil {
		return "", err
	}
	if int(n) > r.Len() {
		return "", errors.New("string exceeds frame length")
	}
	b := make([]byte, n)
	if _, err := r.Read(b); err != nil {
		return "", err
	}
	return string(b), nil
}
