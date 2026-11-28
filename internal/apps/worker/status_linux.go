//go:build linux

package worker

import (
	"context"
	"errors"
)

// Usage implements usageReader: the runtime agent reads the counters of
// the version's control group.
func (p *Podman) Usage(ctx context.Context, name string) (cgroupUsage, error) {
	var ans cgroupAnswer
	if err := p.cgroup(ctx, "usage", name, &ans); err != nil {
		return cgroupUsage{}, err
	}
	if ans.Usage == nil {
		return cgroupUsage{}, errors.New("the app runtime did not measure the app")
	}
	return *ans.Usage, nil
}
