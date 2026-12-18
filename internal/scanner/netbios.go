package scanner

import (
	"encoding/binary"
	"errors"
	"strings"
)

// NetBIOSStatusRequest is a node status (NBSTAT) query for the wildcard name «*».
func NetBIOSStatusRequest(id uint16) []byte {
	b := make([]byte, 0, 50)
	b = binary.BigEndian.AppendUint16(b, id)
	b = append(b, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0) // flags 0, qdcount 1
	name := make([]byte, 16)
	name[0] = '*'
	b = append(b, 0x20)
	for _, c := range name {
		b = append(b, 'A'+c>>4, 'A'+c&0x0f)
	}
	b = append(b, 0)
	b = append(b, 0x00, 0x21, 0x00, 0x01) // NBSTAT, IN
	return b
}

// ParseNetBIOSStatus returns the workstation name (unique <00> entry) from a
// node status response.
func ParseNetBIOSStatus(b []byte, id uint16) (string, error) {
	if len(b) < 12 || binary.BigEndian.Uint16(b[0:2]) != id || b[2]&0x80 == 0 {
		return "", errors.New("netbios: respuesta no válida")
	}
	if binary.BigEndian.Uint16(b[6:8]) == 0 {
		return "", errors.New("netbios: sin respuestas")
	}
	off := 12
	// Answer name: a length-prefixed label sequence or a compression pointer.
	for off < len(b) {
		l := int(b[off])
		if l == 0 {
			off++
			break
		}
		if l&0xc0 == 0xc0 {
			off += 2
			break
		}
		off += 1 + l
	}
	off += 2 + 2 + 4 // type, class, ttl
	if off+3 > len(b) {
		return "", errors.New("netbios: respuesta corta")
	}
	rdlen := int(binary.BigEndian.Uint16(b[off : off+2]))
	off += 2
	if off+rdlen > len(b) || rdlen < 1 {
		return "", errors.New("netbios: respuesta corta")
	}
	n := int(b[off])
	off++
	for i := 0; i < n && off+18 <= len(b); i++ {
		name := strings.TrimRight(string(b[off:off+15]), " \x00")
		suffix := b[off+15]
		group := binary.BigEndian.Uint16(b[off+16:off+18])&0x8000 != 0
		off += 18
		if suffix == 0x00 && !group && name != "" {
			return name, nil
		}
	}
	return "", errors.New("netbios: sin nombre de equipo")
}
