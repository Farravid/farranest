package scanner

import (
	"errors"
	"fmt"
	"net"
	"strings"

	"golang.org/x/net/dns/dnsmessage"
)

// ReverseName is the PTR name of an IPv4 address (4.3.2.1.in-addr.arpa.).
func ReverseName(ip net.IP) string {
	v := ip.To4()
	return fmt.Sprintf("%d.%d.%d.%d.in-addr.arpa.", v[3], v[2], v[1], v[0])
}

// MDNSReverseQuery asks for the PTR of ip, with the «unicast response» bit set.
func MDNSReverseQuery(id uint16, ip net.IP) ([]byte, error) {
	name, err := dnsmessage.NewName(ReverseName(ip))
	if err != nil {
		return nil, err
	}
	m := dnsmessage.Message{
		Header:    dnsmessage.Header{ID: id},
		Questions: []dnsmessage.Question{{Name: name, Type: dnsmessage.TypePTR, Class: dnsmessage.ClassINET | 0x8000}},
	}
	return m.Pack()
}

// ParseMDNSReverse returns the host name (without «.local») answered for ip.
func ParseMDNSReverse(b []byte, ip net.IP) (string, error) {
	var p dnsmessage.Parser
	if _, err := p.Start(b); err != nil {
		return "", err
	}
	if err := p.SkipAllQuestions(); err != nil {
		return "", err
	}
	want := strings.ToLower(ReverseName(ip))
	for {
		h, err := p.AnswerHeader()
		if err != nil {
			break
		}
		if h.Type != dnsmessage.TypePTR || strings.ToLower(h.Name.String()) != want {
			p.SkipAnswer()
			continue
		}
		r, err := p.PTRResource()
		if err != nil {
			return "", err
		}
		return cleanHost(r.PTR.String()), nil
	}
	return "", errors.New("mdns: sin PTR")
}

func cleanHost(s string) string {
	s = strings.TrimSuffix(s, ".")
	s = strings.TrimSuffix(s, ".local")
	return s
}
