package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"

	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/psekashyap/odys/arena/internal/intervention"
	"github.com/psekashyap/odys/arena/internal/server"
)

// startRuntimeControl builds the runtime intervention registry and its
// loopback-only listener, but only when control is explicitly enabled through
// the environment. Disabled (the default) returns a nil registry and a no-op
// stop, so no hook is installed anywhere.
func startRuntimeControl(
	getenv func(string) string,
) (*intervention.Registry, func(), error) {
	return startRuntimeControlWithKafka(getenv, nil)
}

// startRuntimeControlWithKafka is startRuntimeControl plus the Kafka fetch
// pause actions on the same single loopback listener. kafka is served only
// when control is enabled; otherwise nothing is installed.
func startRuntimeControlWithKafka(
	getenv func(string) string,
	kafka intervention.KafkaFetchControl,
) (*intervention.Registry, func(), error) {
	cfg, err := intervention.ControlConfigFromEnv(getenv)
	if err != nil {
		return nil, func() {}, err
	}
	if !cfg.Enabled {
		return nil, func() {}, nil
	}

	registry := intervention.NewRegistry(nil)

	stop, _, err := intervention.ListenWith(cfg, registry, kafka)
	if err != nil {
		return nil, func() {}, err
	}

	return registry, stop, nil
}

// declareSlotProviders tells the intervention registry what each of this
// node's own slots is really backed by, from its own world configuration: a
// datastore slot by that datastore's kind, a queue slot by the transport the
// node actually runs. Once declared, a provider-specific intervention can
// only land on a slot of that provider, whatever an operator's target file
// claims (DB5-011).
//
// queueTransport is empty for a node that runs no consumer; its queue slots
// then have no declared provider and no queue intervention can be applied.
func declareSlotProviders(
	registry *intervention.Registry,
	cfg config.Config,
	slots config.SlotAssignments,
	queueTransport string,
) {
	if registry == nil {
		return
	}

	truth := slots.GroundTruth()
	providers := make(map[string]string, len(truth.Datastores)+len(truth.Queues))
	for slot, ref := range truth.Datastores {
		ds, ok := cfg.Datastores[ref]
		if !ok || ds.Kind == "" {
			continue
		}
		providers[slot] = ds.Kind
	}
	if queueTransport != "" {
		for slot := range truth.Queues {
			providers[slot] = queueTransport
		}
	}

	registry.SetSlotProviders(providers)
}

// businessIntervention avoids a typed-nil interface when control is disabled.
func businessIntervention(
	r *intervention.Registry,
) server.BusinessIntervention {
	if r == nil {
		return nil
	}

	return r
}

// runControl is the `arena-node control <apply|inspect|remove> <json>`
// subcommand, meant to be run inside the pod (for example through kubectl
// exec). It needs no shell and no curl: the request is one JSON argument sent
// to the loopback listener. It accepts only the approved actions: apply,
// inspect and remove, plus the read-only observe.
func runControl(
	ctx context.Context,
	args []string,
	getenv func(string) string,
	stdout io.Writer,
) error {
	if len(args) == 3 && args[0] == "kafka" {
		return runKafkaControl(ctx, args[1], args[2], getenv, stdout)
	}
	if len(args) != 2 {
		return fmt.Errorf("usage: arena-node control <apply|inspect|remove|observe> <request-json> | control kafka <apply|inspect|remove> <request-json>")
	}

	cfg, err := intervention.ControlConfigFromEnv(getenv)
	if err != nil {
		return err
	}
	if !cfg.Enabled {
		return intervention.ErrDisabled
	}

	resp, err := intervention.NewClient(cfg).Do(ctx, args[0], []byte(args[1]))
	if resp.Inventory != nil || resp.Status != nil || resp.Created != nil || resp.Removed != nil || resp.Observation != nil || resp.Error != nil {
		_ = json.NewEncoder(stdout).Encode(resp)
	}

	return err
}

// runKafkaControl is `arena-node control kafka <apply|inspect|remove> <json>`:
// the same loopback control transport, three actions, no shell or curl.
func runKafkaControl(
	ctx context.Context,
	action string,
	body string,
	getenv func(string) string,
	stdout io.Writer,
) error {
	cfg, err := intervention.ControlConfigFromEnv(getenv)
	if err != nil {
		return err
	}
	if !cfg.Enabled {
		return intervention.ErrDisabled
	}

	resp, err := intervention.NewClient(cfg).DoKafka(ctx, action, []byte(body))
	if resp.State != nil || resp.Created != nil || resp.Removed != nil || resp.Error != nil {
		_ = json.NewEncoder(stdout).Encode(resp)
	}

	return err
}
