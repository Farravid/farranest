package oui

// Rebuild oui.csv.gz from the IEEE registries (MA-L, MA-M, MA-S). Offline:
// OUI_FILES=oui.csv,mam.csv,oui36.csv go generate ./internal/oui
//
//go:generate go run ./gen oui.csv.gz
