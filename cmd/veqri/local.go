package main

import (
	"context"
	"errors"
	"log/slog"

	"github.com/veqri/veqri/internal/console"
	"github.com/veqri/veqri/internal/core"
	"github.com/veqri/veqri/internal/hub"
	"github.com/veqri/veqri/internal/pairing"
	"github.com/veqri/veqri/internal/proto"
)

// paired is what the console may do with devices.
type paired struct {
	*pairing.Registry
	hub      *hub.Hub
	settings core.Settings
}

func (p paired) Devices(ctx context.Context) ([]console.Device, error) {
	known, err := p.Registry.Devices(ctx)
	if err != nil {
		return nil, err
	}
	all := make([]console.Device, len(known))
	for i, d := range known {
		all[i] = console.Device{ID: d.ID, Name: d.Name, Role: d.Role, SeenAt: d.SeenAt, Online: p.hub.Connected(d.ID)}
	}
	return all, nil
}

func (p paired) Revoke(ctx context.Context, id string) error {
	err := p.Registry.Revoke(ctx, id)
	if errors.Is(err, pairing.ErrDevice) {
		return proto.Fail(proto.NotFound, core.Text(p.settings.Get().Lang, "Этого устройства уже нет.", "This device is already gone."))
	}
	if err == nil {
		p.hub.Disconnect(id, proto.CloseRevoked, "revoked")
	}
	return err
}

func (p paired) LinkToken(ctx context.Context) (string, error) { return p.ConsoleToken(ctx) }

func quiet() *slog.Logger { return slog.New(slog.DiscardHandler) }
