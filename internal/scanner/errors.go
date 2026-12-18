package scanner

import "errors"

// ErrNoRawSocket: the process lacks CAP_NET_RAW, so ARP and raw ICMP are off.
// The sweep still uses the kernel's neighbour table, unprivileged ping and names.
var ErrNoRawSocket = errors.New("farranest-scanner no tiene el permiso CAP_NET_RAW: sin él no puede hacer el barrido ARP. " +
	"En Docker añade «cap_add: [NET_RAW]» al servicio farranest-scanner (con network_mode: host); " +
	"fuera de Docker: sudo setcap cap_net_raw+ep $(which farranest-scanner)")
