package intervention

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Environment contract. The control listener is disabled unless
// EnvControl is exactly "enabled"; it only ever binds 127.0.0.1.
const (
	EnvControl     = "ARENA_RUNTIME_CONTROL"
	EnvControlPort = "ARENA_RUNTIME_CONTROL_PORT"

	DefaultPort = 17071
	loopback    = "127.0.0.1"
	maxBody     = 4096
)

// ControlConfig is the resolved listener configuration.
type ControlConfig struct {
	Enabled bool
	Port    int
}

// ControlConfigFromEnv resolves the listener configuration. Anything other
// than the exact value "enabled" leaves control disabled.
func ControlConfigFromEnv(getenv func(string) string) (ControlConfig, error) {
	if getenv(EnvControl) != "enabled" {
		return ControlConfig{}, nil
	}

	port := DefaultPort
	if raw := getenv(EnvControlPort); raw != "" {
		p, err := strconv.Atoi(raw)
		if err != nil || p < 1024 || p > 65535 {
			return ControlConfig{}, fail(ErrKindMalformed, "%s must be a port in 1024..65535", EnvControlPort)
		}
		port = p
	}

	return ControlConfig{Enabled: true, Port: port}, nil
}

func (c ControlConfig) Addr() string { return net.JoinHostPort(loopback, strconv.Itoa(c.Port)) }

// Requests and responses of the private control protocol.
type InspectRequest struct {
	Key  string    `json:"key"`
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
}

type RemoveRequest struct {
	Key string `json:"key"`
}

type Response struct {
	Inventory   *[]InventoryEntry `json:"inventory,omitempty"`
	Created     *bool             `json:"created,omitempty"`
	Removed     *bool             `json:"removed,omitempty"`
	Status      *Status           `json:"status,omitempty"`
	Observation *PathObservation  `json:"observation,omitempty"`
	Error       *Error            `json:"error,omitempty"`
}

// These actions are the entire control surface: three that manage an
// intervention, and one read-only observation of passive workload counters.
const (
	ActionApply     = "apply"
	ActionInspect   = "inspect"
	ActionRemove    = "remove"
	ActionObserve   = "observe"
	ActionInventory = "inventory"
)

// Handler serves the control protocol for a registry. It is never mounted on
// the business server; only the loopback listener serves it.
func Handler(reg *Registry) http.Handler {
	mux := http.NewServeMux()
	for _, action := range []string{ActionApply, ActionInspect, ActionRemove, ActionObserve, ActionInventory} {
		action := action
		mux.HandleFunc("/v1/"+action, func(w http.ResponseWriter, r *http.Request) {
			serve(reg, action, w, r)
		})
	}

	return mux
}

func serve(reg *Registry, action string, w http.ResponseWriter, r *http.Request) {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if ip := net.ParseIP(host); err != nil || ip == nil || !ip.IsLoopback() {
		reply(w, http.StatusForbidden, Response{Error: &Error{Kind: ErrKindMalformed, Detail: "loopback only"}})

		return
	}
	if r.Method != http.MethodPost {
		reply(w, http.StatusMethodNotAllowed, Response{Error: &Error{Kind: ErrKindMalformed, Detail: "POST only"}})

		return
	}

	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
	dec.DisallowUnknownFields()

	var (
		spec      Spec
		insp      InspectRequest
		rem       RemoveRequest
		obs       ObserveRequest
		derr      error
		inventory struct{}
	)
	switch action {
	case ActionApply:
		derr = dec.Decode(&spec)
	case ActionInspect:
		derr = dec.Decode(&insp)
	case ActionRemove:
		derr = dec.Decode(&rem)
	case ActionObserve:
		derr = dec.Decode(&obs)
	case ActionInventory:
		derr = dec.Decode(&inventory)
	}
	// Fail closed: nothing is applied until the whole body has been read and
	// found to be exactly one well-formed request.
	if derr != nil || dec.More() {
		reply(w, http.StatusBadRequest, Response{Error: &Error{Kind: ErrKindMalformed, Detail: "request body is not valid"}})

		return
	}

	var resp Response
	switch action {
	case ActionInventory:
		entries := reg.Inventory()
		// At the retention bound, ended keys may have been pruned. Never
		// present a partial history as proof of a fault-free baseline.
		if len(entries) >= maxRecords {
			reply(w, http.StatusConflict, Response{Error: &Error{Kind: ErrKindBusy, Detail: "inventory history saturated"}})
			return
		}
		resp = Response{Inventory: &entries}
	case ActionApply:
		st, created, err := reg.Apply(spec)
		if err != nil {
			var ie *Error
			if !errors.As(err, &ie) {
				ie = &Error{Kind: ErrKindMalformed, Detail: "request rejected"}
			}
			reply(w, http.StatusBadRequest, Response{Error: ie})

			return
		}
		resp = Response{Created: &created, Status: &st}
	case ActionInspect:
		st := reg.Inspect(insp.Key, insp.From, insp.To)
		resp = Response{Status: &st}
	case ActionRemove:
		removed := reg.Remove(rem.Key)
		resp = Response{Removed: &removed}
	case ActionObserve:
		o, err := reg.Observe(obs.Path, obs.From, obs.To)
		if err != nil {
			var ie *Error
			if !errors.As(err, &ie) {
				ie = &Error{Kind: ErrKindMalformed, Detail: "request rejected"}
			}
			reply(w, http.StatusBadRequest, Response{Error: ie})

			return
		}
		resp = Response{Observation: &o}
	}

	reply(w, http.StatusOK, resp)
}

func reply(w http.ResponseWriter, status int, resp Response) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(resp)
}

// Listen starts the loopback control listener. It returns (nil, nil) when
// control is disabled. The returned stop function shuts the listener down.
func Listen(cfg ControlConfig, reg *Registry) (stop func(), addr string, err error) {
	return ListenWith(cfg, reg, nil)
}

// ListenWith is Listen plus, when kf is non-nil, the Kafka fetch pause actions
// on the same loopback listener. There is still exactly one listener.
func ListenWith(cfg ControlConfig, reg *Registry, kf KafkaFetchControl) (stop func(), addr string, err error) {
	if !cfg.Enabled {
		return nil, "", nil
	}

	ln, err := net.Listen("tcp", cfg.Addr())
	if err != nil {
		return nil, "", fmt.Errorf("runtime control listen: %w", err)
	}

	srv := &http.Server{Handler: HandlerWithKafka(reg, kf), ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = srv.Serve(ln) }()

	return func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	}, ln.Addr().String(), nil
}

// Client is the narrow control client used by the arena-node control
// subcommand. It talks only to a loopback address, over plain net/http.
type Client struct {
	Addr string
	HTTP *http.Client
}

// NewClient builds a client for the resolved control config.
func NewClient(cfg ControlConfig) Client {
	return Client{Addr: cfg.Addr(), HTTP: &http.Client{Timeout: 5 * time.Second}}
}

// Do posts one action. The body must be the action's request JSON. A
// disabled or absent listener yields ErrDisabled.
func (c Client) Do(ctx context.Context, action string, body []byte) (Response, error) {
	switch action {
	case ActionApply, ActionInspect, ActionRemove, ActionObserve, ActionInventory:
	default:
		return Response{}, fail(ErrKindUnsupported, "unknown action %q", action)
	}

	host, _, err := net.SplitHostPort(c.Addr)
	if err != nil || host != loopback {
		return Response{}, fail(ErrKindMalformed, "control address must be %s", loopback)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+c.Addr+"/v1/"+action, bytes.NewReader(body))
	if err != nil {
		return Response{}, fail(ErrKindMalformed, "build request")
	}
	req.Header.Set("Content-Type", "application/json")

	hc := c.HTTP
	if hc == nil {
		hc = http.DefaultClient
	}
	res, err := hc.Do(req)
	if err != nil {
		return Response{}, fail(ErrKindDisabled, "control listener is not reachable on %s (disabled or not running)", c.Addr)
	}
	defer res.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(res.Body, maxBody*16))
	if err != nil {
		return Response{}, fail(ErrKindMalformed, "read response")
	}

	var resp Response
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&resp); err != nil {
		return Response{}, fail(ErrKindMalformed, "response is not valid")
	}
	if resp.Error != nil {
		return resp, resp.Error
	}

	return resp, nil
}

// DoKafka posts one Kafka fetch pause action (apply, inspect or remove) over
// the same loopback-only client. A disabled or absent listener yields
// ErrDisabled, so the caller fails closed.
func (c Client) DoKafka(ctx context.Context, action string, body []byte) (KafkaResponse, error) {
	switch action {
	case ActionApply, ActionInspect, ActionRemove:
	default:
		return KafkaResponse{}, fail(ErrKindUnsupported, "unknown action %q", action)
	}

	host, _, err := net.SplitHostPort(c.Addr)
	if err != nil || host != loopback {
		return KafkaResponse{}, fail(ErrKindMalformed, "control address must be %s", loopback)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+c.Addr+"/v1/kafka/"+action, bytes.NewReader(body))
	if err != nil {
		return KafkaResponse{}, fail(ErrKindMalformed, "build request")
	}
	req.Header.Set("Content-Type", "application/json")

	hc := c.HTTP
	if hc == nil {
		hc = http.DefaultClient
	}
	res, err := hc.Do(req)
	if err != nil {
		return KafkaResponse{}, fail(ErrKindDisabled, "control listener is not reachable on %s (disabled or not running)", c.Addr)
	}
	defer res.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(res.Body, maxBody*16))
	if err != nil {
		return KafkaResponse{}, fail(ErrKindMalformed, "read response")
	}

	var resp KafkaResponse
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&resp); err != nil {
		return KafkaResponse{}, fail(ErrKindMalformed, "response is not valid")
	}
	if resp.Error != nil {
		return resp, resp.Error
	}

	return resp, nil
}
