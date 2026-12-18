package scanner

import "errors"

// ErrNoRawSocket: the process lacks CAP_NET_RAW, so ARP and raw ICMP are off.
// The sweep still uses the kernel's neighbour table, unprivileged ping and names.
var ErrNoRawSocket = errors.New("farranest-scanner lacks the CAP_NET_RAW permission: without it it cannot do the ARP sweep. " +
	"In Docker add 'cap_add: [NET_RAW]' to the farranest-scanner service (with network_mode: host); " +
	"outside Docker: sudo setcap cap_net_raw+ep $(which farranest-scanner)")
