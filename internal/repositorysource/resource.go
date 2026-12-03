package repositorysource

import (
	"errors"
	"strconv"
)

var errResource = errors.New("repository resource limit unavailable or exceeded")

func normalizeResources(l ResourceLimits) (ResourceLimits, error) {
	if l.MaxPackBytes == 0 {
		l.MaxPackBytes = 64 << 20
	}
	if l.MaxExpandedBytes == 0 {
		l.MaxExpandedBytes = 256 << 20
	}
	if l.MaxCheckoutBytes == 0 {
		l.MaxCheckoutBytes = 256 << 20
	}
	if l.MaxObjects == 0 {
		l.MaxObjects = 65536
	}
	if l.CPUSeconds == 0 {
		l.CPUSeconds = 15
	}
	if l.AddressSpaceBytes == 0 {
		l.AddressSpaceBytes = 768 << 20
	}
	if l.QuotaBytes == 0 {
		l.QuotaBytes = 2 << 30
	}
	if l.MaxPackBytes < 1024 || l.MaxPackBytes > 256<<20 || l.MaxExpandedBytes < 1 || l.MaxExpandedBytes > 1<<30 || l.MaxCheckoutBytes < 1 || l.MaxCheckoutBytes > 1<<30 || l.MaxObjects > 1<<20 || l.CPUSeconds > 120 || l.AddressSpaceBytes < 64<<20 || l.AddressSpaceBytes > 4<<30 || l.QuotaBytes < resourceReservation(l) || l.QuotaBytes > 1<<40 {
		return ResourceLimits{}, errResource
	}
	return l, nil
}

// Fetch is forced to one pack/index pair. Checkout copies that pair and its
// separately counted file contents. This also reserves temporary pack/index
// publication space and fixed metadata. No auto-GC/repack/loose unpack is allowed.
func resourceReservation(l ResourceLimits) int64 {
	return 4*l.MaxPackBytes + l.MaxCheckoutBytes + (1 << 20)
}
func resourceArguments(l ResourceLimits) []string {
	bound := func(value uint64) string { v := strconv.FormatUint(value, 10); return v + ":" + v }
	return []string{"--fsize=" + bound(uint64(l.MaxPackBytes)), "--cpu=" + bound(l.CPUSeconds), "--as=" + bound(l.AddressSpaceBytes), "--core=0:0", "--nofile=128:128", "--"}
}

// ResourceLimits separates compressed input, expanded objects, materialized
// checkout bytes and inherited operating-system process limits.
type ResourceLimits struct {
	MaxPackBytes      int64
	MaxExpandedBytes  int64
	MaxCheckoutBytes  int64
	MaxObjects        uint32
	CPUSeconds        uint64
	AddressSpaceBytes uint64
	QuotaBytes        int64
}
