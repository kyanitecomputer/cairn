// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package redfishbmc

import (
	"context"

	"src.kyanite.computer/redfish/gen"
	"src.kyanite.computer/redfish/update"
)

// Inventory implements update.Backend. The firmware inventory is the running
// BMC image and the software inventory the revisions of the sources it was
// built from. Nothing is updateable: the BMC installs no images yet, so the
// update actions are not offered.
func (p *provider) Inventory(context.Context) (*update.Inventory, error) {
	fw := p.cfg.Firmware
	inv := &update.Inventory{
		Firmware: []*gen.SoftwareInventory{{
			Id:           firmwareID,
			Name:         "BMC Firmware",
			Manufacturer: "Kyanite",
			Version:      fw.Version,
			Updateable:   new(false),
			Status:       healthy(),
		}},
	}
	for _, c := range fw.Components {
		inv.Software = append(inv.Software, &gen.SoftwareInventory{
			Id:         c.Name,
			Name:       c.Name,
			Version:    c.Revision,
			Updateable: new(false),
			Status:     healthy(),
		})
	}
	return inv, nil
}
