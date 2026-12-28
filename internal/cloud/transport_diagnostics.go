package cloud

import (
	"crypto/tls"
	"sort"
	"sync"
	"time"

	"beacon/internal/audit"
)

// TransportObservation is local agent-reported evidence for the gateway leg.
// No URLs, credentials, response bodies, or application payloads are retained.
type TransportObservation struct {
	Channel        string          `json:"channel"`
	Leg            string          `json:"leg"`
	Policy         TransportPolicy `json:"policy"`
	State          string          `json:"state"`
	Protection     string          `json:"protection"`
	ConnectionID   uint64          `json:"connection_id"`
	ObservedAt     *time.Time      `json:"observed_at,omitempty"`
	TLSVersion     string          `json:"tls_version,omitempty"`
	Group          string          `json:"group,omitempty"`
	Resumed        bool            `json:"resumed"`
	PolicyEnforced bool            `json:"policy_enforced"`
}

type Diagnostics struct {
	mu       sync.Mutex
	next     uint64
	entries  map[string]TransportObservation
	failures map[string]bool
}

var TransportDiagnostics = &Diagnostics{}

func (d *Diagnostics) begin(channel string, p TransportPolicy) uint64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.entries == nil {
		d.entries = make(map[string]TransportObservation)
		d.failures = make(map[string]bool)
	}
	// Bound diagnostics even if configured tunnel identifiers change repeatedly.
	if _, ok := d.entries[channel]; !ok && len(d.entries) >= 64 {
		oldest := ""
		var generation uint64 = ^uint64(0)
		for key, v := range d.entries {
			if v.ConnectionID < generation {
				oldest = key
				generation = v.ConnectionID
			}
		}
		delete(d.entries, oldest)
		delete(d.failures, oldest)
	}
	d.next++
	d.entries[channel] = TransportObservation{Channel: channel, Leg: "agent_to_gateway", Policy: p, State: "connecting", Protection: "unknown", ConnectionID: d.next}
	return d.next
}
func (d *Diagnostics) observed(channel string, id uint64, cs *tls.ConnectionState, live bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	v, ok := d.entries[channel]
	if !ok || v.ConnectionID != id {
		return
	}
	now := time.Now().UTC()
	v.ObservedAt = &now
	v.State = "observed"
	if live {
		v.State = "connected"
	}
	v.Protection = "no_tls"
	if cs != nil {
		v.TLSVersion = tls.VersionName(cs.Version)
		v.Group = cs.CurveID.String()
		v.Resumed = cs.DidResume
		v.Protection = "other_tls"
		if cs.DidResume {
			v.Protection = "unknown"
		} else if cs.Version == tls.VersionTLS13 && hybrid(cs.CurveID) {
			v.Protection = "hybrid"
		}
	}
	v.PolicyEnforced = v.Policy == RequireHybrid && v.Protection == "hybrid" && !v.Resumed
	d.entries[channel] = v
	delete(d.failures, channel)
}
func (d *Diagnostics) clear(channel string, id uint64, state string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	v, ok := d.entries[channel]
	if !ok || v.ConnectionID != id {
		return
	}
	d.entries[channel] = TransportObservation{Channel: channel, Leg: v.Leg, Policy: v.Policy, State: state, Protection: "unknown", ConnectionID: id}
}
func (d *Diagnostics) failed(channel string, id uint64) {
	d.mu.Lock()
	v, ok := d.entries[channel]
	record := ok && v.ConnectionID == id && v.Policy == RequireHybrid && !d.failures[channel]
	if record {
		d.failures[channel] = true
	}
	d.mu.Unlock()
	d.clear(channel, id, "failed")
	if record {
		audit.Log(audit.Event{Action: "cloud_transport", Source: "agent", Status: "failed", Detail: "required hybrid cloud connection failed", Payload: map[string]any{"channel": channel, "policy": string(RequireHybrid)}})
	}
}
func (d *Diagnostics) disconnected(channel string, id uint64) { d.clear(channel, id, "disconnected") }
func (d *Diagnostics) Snapshot() []TransportObservation {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([]TransportObservation, 0, len(d.entries))
	for _, v := range d.entries {
		if v.ObservedAt != nil {
			t := *v.ObservedAt
			v.ObservedAt = &t
		}
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Channel < out[j].Channel })
	return out
}
