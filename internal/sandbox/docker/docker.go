// package docker is the fallback Driver, backed by the Docker API. For
// development and non-Linux hosts, so checks done through exec are accepted.
package docker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"

	"github.com/ursus161/shellcamp/internal/sandbox"
)

const (
	label       = "shellcamp.session"
	maxFileSize = 1 << 20  // ReadFile cap
	maxOutput   = 64 << 10 // RunScript output cap
)

type Driver struct {
	c       *client.Client
	network string
}

// New takes the docker network sandboxes join: "none" isolates them,
// "bridge" gives them docker's NAT and DNS.
func New(network string) (*Driver, error) {
	c, err := client.New(client.FromEnv, client.WithAPIVersionNegotiation())
	if err != nil {
		return nil, err
	}
	return &Driver{c: c, network: network}, nil
}

func name(id string) string { return "shellcamp-s-" + id }

func (d *Driver) Create(ctx context.Context, s sandbox.Spec) error {
	if s.Limits.MemoryMB == 0 || s.Limits.CPUMillis == 0 || s.Limits.Pids == 0 {
		return errors.New("sandbox: memory, cpu and pids limits must be set") // docker reads 0 as unlimited
	}
	mem := int64(s.Limits.MemoryMB) << 20
	hc := &container.HostConfig{
		NetworkMode: container.NetworkMode(d.network),
		Init:        new(true), // reaps orphans, sleep would leave zombies
		SecurityOpt: []string{"no-new-privileges"},
		Resources: container.Resources{
			Memory:     mem,
			MemorySwap: mem, // equal to Memory = no swap
			NanoCPUs:   int64(s.Limits.CPUMillis) * 1e6,
			PidsLimit:  new(int64(s.Limits.Pids)),
		},
	}
	if s.Profile == sandbox.ProfileSyslab {
		// shortcut: unconfined seccomp leaves netfilter reachable with NET_ADMIN, unlike native; fine for the dev fallback.
		hc.CapAdd = []string{"SYS_PTRACE", "NET_ADMIN"}
		hc.SecurityOpt = append(hc.SecurityOpt, "seccomp=unconfined")
	}
	// shortcut: TmpfsMB ignored, the writable layer is unbounded; fine for a dev fallback.
	_, err := d.c.ContainerCreate(ctx, client.ContainerCreateOptions{
		Name: name(s.ID),
		Config: &container.Config{
			Image:      s.Image,
			WorkingDir: "/root", // where a login would start; exec starts here too
			Hostname:   "shellcamp",
			Cmd:        []string{"sleep", "infinity"}, // shells come through exec
			Labels:     map[string]string{label: s.ID},
		},
		HostConfig: hc,
	})
	if err != nil && !errdefs.IsConflict(err) { // conflict = already created, Create is idempotent
		return notFound(err) // missing image
	}
	if _, err = d.c.ContainerStart(ctx, name(s.ID), client.ContainerStartOptions{}); err != nil {
		d.Destroy(context.WithoutCancel(ctx), s.ID)
	}
	return err
}

func (d *Driver) Destroy(ctx context.Context, id string) error {
	_, err := d.c.ContainerRemove(ctx, name(id), client.ContainerRemoveOptions{Force: true, RemoveVolumes: true})
	if errdefs.IsNotFound(err) {
		return nil
	}
	return err
}

func (d *Driver) List(ctx context.Context) ([]string, error) {
	res, err := d.c.ContainerList(ctx, client.ContainerListOptions{
		All:     true, // stopped ones too, so they get cleaned
		Filters: make(client.Filters).Add("label", label),
	})
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(res.Items))
	for _, c := range res.Items {
		ids = append(ids, c.Labels[label])
	}
	return ids, nil
}

func (d *Driver) Stats(ctx context.Context, id string) (sandbox.Stats, error) {
	res, err := d.c.ContainerStats(ctx, name(id), client.ContainerStatsOptions{})
	if err != nil {
		return sandbox.Stats{}, notFound(err)
	}
	defer res.Body.Close()
	var s container.StatsResponse
	if err := json.NewDecoder(res.Body).Decode(&s); err != nil {
		return sandbox.Stats{}, err
	}
	return sandbox.Stats{
		CPUUsageUsec: s.CPUStats.CPUUsage.TotalUsage / 1000, // docker gives ns
		MemoryBytes:  s.MemoryStats.Usage,
		Pids:         uint32(s.PidsStats.Current),
	}, nil
}

func notFound(err error) error {
	if errdefs.IsNotFound(err) {
		return fmt.Errorf("%w: %v", sandbox.ErrNotFound, err) // keep docker's detail, e.g. which image
	}
	return err
}
