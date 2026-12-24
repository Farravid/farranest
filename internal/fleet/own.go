package fleet

import "github.com/farravid/farranest/internal/own"

// MayStopFarranest is own.MayStop for the containers of the fleet.
func MayStopFarranest(cts []ContainerView, container string, machine int64, unit string) bool {
	refs := make([]own.Container, len(cts))
	for i, c := range cts {
		refs[i] = own.Container{ID: c.ID, Name: c.Name, MachineID: c.MachineID, NetworkMode: c.NetworkMode, Self: c.Self}
	}
	return own.MayStop(refs, container, machine, unit)
}
