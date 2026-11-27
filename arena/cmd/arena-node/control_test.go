package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"strconv"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/intervention"
)

func freeLoopbackPort(t *testing.T) string {
	t.Helper()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	return strconv.Itoa(ln.Addr().(*net.TCPAddr).Port)
}

func TestRuntimeControlDisabledByDefault(t *testing.T) {
	reg, stop, err := startRuntimeControl(func(string) string { return "" })
	defer stop()
	if err != nil || reg != nil {
		t.Fatalf("default must install nothing: %v %v", reg, err)
	}
	if businessIntervention(reg) != nil {
		t.Fatal("disabled control produced a non-nil business hook (typed nil)")
	}

	var out bytes.Buffer
	err = runControl(context.Background(), []string{"inspect", `{"key":"k"}`}, func(string) string { return "" }, &out)
	if !isDisabled(err) || out.Len() != 0 {
		t.Fatalf("control against a disabled node: %v %q", err, out.String())
	}
}

func isDisabled(err error) bool {
	return err != nil && err.(*intervention.Error).Is(intervention.ErrDisabled)
}

func TestControlSubcommandAppliesInspectsRemoves(t *testing.T) {
	port := freeLoopbackPort(t)
	env := map[string]string{intervention.EnvControl: "enabled", intervention.EnvControlPort: port}
	getenv := func(k string) string { return env[k] }

	reg, stop, err := startRuntimeControl(getenv)
	if err != nil || reg == nil {
		t.Fatalf("enabled control: %v %v", reg, err)
	}
	defer stop()

	run := func(action string, body any) (intervention.Response, error) {
		raw, _ := json.Marshal(body)
		var out bytes.Buffer
		err := runControl(context.Background(), []string{action, string(raw)}, getenv, &out)
		var resp intervention.Response
		if out.Len() > 0 {
			if derr := json.Unmarshal(out.Bytes(), &resp); derr != nil {
				t.Fatalf("stdout is not one JSON response: %q", out.String())
			}
		}

		return resp, err
	}

	spec := intervention.Spec{Key: "k1", Operation: intervention.ServiceLatency, Params: map[string]int64{"latency_ms": 10}, ExpiresAt: time.Now().Add(time.Minute)}
	resp, err := run("apply", spec)
	if err != nil || !*resp.Created {
		t.Fatalf("apply: %+v %v", resp, err)
	}
	resp, err = run("inspect", intervention.InspectRequest{Key: "k1"})
	if err != nil || !resp.Status.Active {
		t.Fatalf("inspect: %+v %v", resp, err)
	}
	resp, err = run("remove", intervention.RemoveRequest{Key: "k1"})
	if err != nil || !*resp.Removed {
		t.Fatalf("remove: %+v %v", resp, err)
	}

	// Only the three actions and well-formed requests are accepted.
	for _, args := range [][]string{{"exec", `{}`}, {"apply"}, {"apply", `{"key":"k"}`}, {"apply", `{"cmd":"id"}`}, {"apply", "x", "y"}} {
		var out bytes.Buffer
		if err := runControl(context.Background(), args, getenv, &out); err == nil {
			t.Errorf("args %v accepted", args)
		}
	}
}
