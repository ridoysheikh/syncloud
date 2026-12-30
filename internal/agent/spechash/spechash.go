// Package spechash identifies a task spec's content. The agent recreates a
// container when it changes; the controller compares it with what a node runs.
package spechash

import (
	"crypto/sha256"
	"encoding/hex"

	"google.golang.org/protobuf/proto"

	agentv1 "github.com/ridoysheikh/syncloud/internal/gen/syncloud/agent/v1"
)

// Of hashes spec. Credentials rotate and resource weights are updated in
// place: neither changes the container.
func Of(spec *agentv1.TaskSpec) string {
	if spec.GetRegistryAuth() != "" || spec.GetRegistryCa() != "" || spec.GetCpuShares() != 0 || spec.GetMemoryReservationBytes() != 0 {
		spec = proto.Clone(spec).(*agentv1.TaskSpec)
		spec.RegistryAuth, spec.RegistryCa = "", ""
		spec.CpuShares, spec.MemoryReservationBytes = 0, 0
	}
	b, err := proto.MarshalOptions{Deterministic: true}.Marshal(spec)
	if err != nil {
		panic(err)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:8])
}
