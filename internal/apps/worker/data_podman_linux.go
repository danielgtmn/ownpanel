//go:build linux

package worker

import (
	"context"
	"io"
	"path/filepath"
	"strings"

	"github.com/danielgtmn/ownpanel/internal/apps/appdata"
)

func (p *Podman) agent() *agentClient {
	if p.client == nil {
		p.client = newAgentClient(p.Agent)
	}
	return p.client
}

// PrepareData implements Runtime.
func (p *Podman) PrepareData(ctx context.Context, dir string, idBase int64) error {
	return p.agent().data(ctx, dataOpPrepare, appOfDataDir(dir), idBase, nil, nil)
}

// PackData implements Runtime.
func (p *Podman) PackData(ctx context.Context, _, app string, idBase int64, o appdata.PackOptions, w io.Writer) error {
	return p.agent().dataPack(ctx, app, idBase, o, w)
}

// UnpackData implements Runtime.
func (p *Podman) UnpackData(ctx context.Context, _, app string, idBase int64, r io.Reader) error {
	return p.agent().data(ctx, dataOpUnpack, app, idBase, r, nil)
}

// SwapData implements Runtime.
func (p *Podman) SwapData(ctx context.Context, dir string) error {
	// The ids do not matter for a swap; the folder belongs to the app.
	return p.agent().data(ctx, dataOpSwap, appOfDataDir(dir), 1, nil, nil)
}

// RepairData implements Runtime.
func (p *Podman) RepairData(ctx context.Context, dir string, idBase int64) error {
	return p.agent().data(ctx, dataOpRepair, appOfDataDir(dir), idBase, nil, nil)
}

// DropData implements Runtime.
func (p *Podman) DropData(ctx context.Context, dir string) error {
	return p.agent().data(ctx, dataOpDrop, appOfDataDir(dir), 1, nil, nil)
}

// PrepareSocket implements Runtime.
func (p *Podman) PrepareSocket(ctx context.Context, dir string, owner int64) error {
	return p.agent().prepareSocket(ctx, strings.TrimSuffix(filepath.Base(dir), ".new"), owner)
}

// PrepareTLS implements Runtime.
func (p *Podman) PrepareTLS(ctx context.Context, dir string, owner int64) error {
	return p.agent().prepareTLS(ctx, strings.TrimSuffix(filepath.Base(dir), ".new"), owner)
}

// Exec implements Runtime.
func (p *Podman) Exec(ctx context.Context, name, engine, op string, in io.Reader, out io.Writer) (ExecResult, error) {
	return p.agent().exec(ctx, name, engine, op, in, out)
}
