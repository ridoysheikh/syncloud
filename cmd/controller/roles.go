package main

import (
	"fmt"

	"github.com/ridoysheikh/syncloud/internal/ha"
)

// refuseOnStandby stops a command that acts on the database on a server
// that only holds a copy of it: the change would be lost, and could damage
// the copy while it is written.
func refuseOnStandby(dataDir string) error {
	local, err := ha.ReadLocal(dataDir)
	if err != nil || local == nil || local.Leads {
		return err
	}
	leader := "the leading controller"
	if c, err := ha.ReadCluster(dataDir); err == nil && c != nil && c.Leader != "" {
		leader = c.Leader
	}
	return fmt.Errorf("this is a standby controller: run it on %s", leader)
}
