package main

import (
	"context"
	"testing"

	"github.com/mariodragut/whatsapp-chat/internal/domain"
	"github.com/mariodragut/whatsapp-chat/internal/transport"
	"github.com/mariodragut/whatsapp-chat/internal/transport/sim"
)

type fakeMeta struct{}

func (fakeMeta) Send(context.Context, domain.Outbound) error { return nil }

func TestBuildSenders(t *testing.T) {
	hub := sim.NewHub()
	wa := fakeMeta{}
	cases := []struct {
		name       string
		mode       string
		hub        *sim.Hub
		meta       transport.Sender
		wantSim    transport.Sender // nil = no entry
		wantWhatsA transport.Sender
	}{
		{"sim: all users via hub", "sim", hub, nil, hub, hub},
		{"meta with simulator", "meta", hub, wa, hub, wa},
		{"meta without simulator", "meta", nil, wa, nil, wa},
		{"both", "both", hub, wa, hub, wa},
		{"both without simulator", "both", nil, wa, nil, wa},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := buildSenders(c.mode, c.hub, c.meta)
			check := func(ch domain.Channel, want transport.Sender) {
				s, ok := got[ch]
				if want == nil {
					if ok {
						t.Errorf("%s: unexpected sender %T", ch, s)
					}
					return
				}
				if !ok || s != want {
					t.Errorf("%s: got %T (present %v), want %T", ch, s, ok, want)
				}
			}
			check(domain.ChannelSim, c.wantSim)
			check(domain.ChannelWhatsApp, c.wantWhatsA)
			if len(got) > 2 {
				t.Errorf("unexpected extra senders: %v", got)
			}
		})
	}
}
