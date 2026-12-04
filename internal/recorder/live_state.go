package recorder

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"math"
	"slices"
	"strings"

	"github.com/swiftj/homebridge-mcp/internal/hblog"
	"github.com/swiftj/homebridge-mcp/internal/hbui"
	"github.com/swiftj/homebridge-mcp/internal/socketio"
)

// serviceState is what the recorder keeps of one accessory service: its
// names for snapshots and the latest numeric or boolean value per
// characteristic type.
type serviceState struct {
	serviceName, name, typ string
	// instance is the username of the bridge that published it.
	instance string
	values   map[string]any
	// hadValues: some characteristic once had a value, so all-null means
	// unreachable rather than not yet read.
	hadValues   bool
	unreachable bool
}

// bridgeState is the latest status of one child bridge.
type bridgeState struct {
	username        string // as reported
	status          string
	pid             any // float64, or nil when absent
	manuallyStopped bool
	name, plugin    string
}

func (b bridgeState) same(o bridgeState) bool {
	return b.status == o.status && b.pid == o.pid && b.manuallyStopped == o.manuallyStopped
}

// characteristic is one (type, value) pair of a service.
type characteristic struct {
	typ   string
	value any
}

// characteristicsOf reads a service's characteristics, from
// serviceCharacteristics or, when the UI sent none, from values.
func characteristicsOf(a hbui.Accessory) []characteristic {
	if len(a.ServiceCharacteristics) > 0 {
		out := make([]characteristic, 0, len(a.ServiceCharacteristics))
		for _, c := range a.ServiceCharacteristics {
			if c.Type != "" {
				out = append(out, characteristic{c.Type, c.Value})
			}
		}
		return out
	}
	out := make([]characteristic, 0, len(a.Values))
	for _, k := range slices.Sorted(maps.Keys(a.Values)) {
		out = append(out, characteristic{k, a.Values[k]})
	}
	return out
}

// recordable reports whether v is stored as a KindValue: a finite number
// or a bool.
func recordable(v any) (any, bool) {
	switch v := v.(type) {
	case bool:
		return v, true
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return nil, false
		}
		return v, true
	}
	return nil, false
}

// applyServices merges services into the latest values and returns the
// records of what changed. full means list is every service (the first
// push after connecting, or a REST poll): services missing from it are
// forgotten, and the first full list also writes a snapshot.
func (r *recorder) applyServices(list []hbui.Accessory, full bool) ([]Record, []Change) {
	var recs []Record
	var changes []Change
	r.mu.Lock()
	defer r.mu.Unlock()
	seen := make(map[string]bool, len(list))
	for _, a := range list {
		id := a.UniqueID
		if id == "" {
			continue
		}
		seen[id] = true
		st := r.services[id]
		if st == nil {
			st = &serviceState{values: map[string]any{}}
			r.services[id] = st
		}
		st.serviceName, st.typ = a.ServiceName, a.Type
		st.name, _ = a.AccessoryInformation["Name"].(string)
		if inst, ok := a.Raw["instance"].(map[string]any); ok {
			st.instance, _ = inst["username"].(string)
		}

		chars := characteristicsOf(a)
		if len(chars) == 0 {
			continue
		}
		answering := slices.ContainsFunc(chars, func(c characteristic) bool { return c.value != nil })
		changed := false
		if !answering {
			if st.hadValues && !st.unreachable {
				st.unreachable = true
				recs = append(recs, Record{Kind: KindEvent, Event: EventUnreachable, ID: id,
					Data: map[string]any{"serviceName": st.serviceName}})
				changes = append(changes, Change{Kind: ChangeAccessory, ID: id})
			}
			continue
		}
		// Values coming back are all recorded again, so a series shows them
		// even when they equal the last ones before the gap.
		force := false
		if st.unreachable {
			st.unreachable = false
			force = true
			changed = true
			recs = append(recs, Record{Kind: KindEvent, Event: EventReachable, ID: id,
				Data: map[string]any{"serviceName": st.serviceName}})
		}
		st.hadValues = true
		for _, c := range chars {
			v, ok := recordable(c.value)
			if !ok {
				continue
			}
			if old, has := st.values[c.typ]; has && old == v && !force {
				continue
			}
			st.values[c.typ] = v
			changed = true
			recs = append(recs, Record{Kind: KindValue, ID: id, Type: c.typ, Value: v})
		}
		if changed {
			changes = append(changes, Change{Kind: ChangeAccessory, ID: id})
		}
	}
	if full {
		for id := range r.services {
			if !seen[id] {
				delete(r.services, id)
			}
		}
		if !r.snapshotDone {
			r.snapshotDone = true
			recs = append(recs, r.snapshotLocked())
		}
	}
	return recs, changes
}

// snapshotLocked is an EventSnapshot of the live accessories. r.mu held.
func (r *recorder) snapshotLocked() Record {
	ids := slices.Sorted(maps.Keys(r.services))
	list := make([]any, 0, len(ids))
	for _, id := range ids {
		st := r.services[id]
		bridge := ""
		if _, ok := r.bridges[strings.ToUpper(st.instance)]; ok && st.instance != "" {
			bridge = st.instance
		}
		list = append(list, map[string]any{
			"uniqueId":    id,
			"serviceName": st.serviceName,
			"name":        st.name,
			"type":        st.typ,
			"bridge":      bridge,
		})
	}
	return Record{Kind: KindEvent, Event: EventSnapshot, Data: map[string]any{"accessories": list}}
}

// rerecord is every latest value again and a snapshot (hourly).
func (r *recorder) rerecord() []Record {
	r.mu.Lock()
	defer r.mu.Unlock()
	var recs []Record
	for _, id := range slices.Sorted(maps.Keys(r.services)) {
		st := r.services[id]
		if st.unreachable {
			continue
		}
		for _, typ := range slices.Sorted(maps.Keys(st.values)) {
			recs = append(recs, Record{Kind: KindValue, ID: id, Type: typ, Value: st.values[typ]})
		}
	}
	r.snapshotDone = true
	return append(recs, r.snapshotLocked())
}

// applyHBStatus records the Homebridge status when it differs from the last.
func (r *recorder) applyHBStatus(m map[string]any) ([]Record, []Change) {
	status, _ := m["status"].(string)
	if status == "" {
		return nil, nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if status == r.hbStatus {
		return nil, nil
	}
	r.hbStatus = status
	return []Record{{Kind: KindEvent, Event: EventHomebridgeStatus, Data: map[string]any{"status": status}}},
		[]Change{{Kind: ChangeStatus}}
}

// applyBridges records child bridges whose status, pid or manuallyStopped
// differ from the last seen.
func (r *recorder) applyBridges(list []map[string]any) ([]Record, []Change) {
	var recs []Record
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, m := range list {
		b, ok := bridgeFrom(m)
		if !ok {
			continue
		}
		key := strings.ToUpper(b.username)
		old, known := r.bridges[key]
		r.bridges[key] = b
		if known && old.same(b) {
			continue
		}
		data := map[string]any{
			"status":          b.status,
			"manuallyStopped": b.manuallyStopped,
			"name":            b.name,
			"plugin":          b.plugin,
		}
		if b.pid != nil {
			data["pid"] = b.pid
		}
		recs = append(recs, Record{Kind: KindEvent, Event: EventChildBridge, ID: b.username, Data: data})
	}
	if len(recs) == 0 {
		return nil, nil
	}
	return recs, []Change{{Kind: ChangeStatus}}
}

func bridgeFrom(m map[string]any) (bridgeState, bool) {
	var b bridgeState
	b.username, _ = m["username"].(string)
	if b.username == "" {
		return b, false
	}
	b.status, _ = m["status"].(string)
	if pid, ok := m["pid"].(float64); ok {
		b.pid = pid
	}
	b.manuallyStopped, _ = m["manuallyStopped"].(bool)
	b.name, _ = m["name"].(string)
	b.plugin, _ = m["plugin"].(string)
	return b, true
}

// accessoriesFeed follows /accessories.
func (r *recorder) accessoriesFeed() *feed {
	full := true
	return &feed{
		name:      "accessories",
		namespace: "/accessories",
		awaitData: "accessories-data",
		reset:     func() { full = true },
		subscribe: func(ctx context.Context, s Socket) error { return s.Emit(ctx, "get-accessories") },
		handle: func(ctx context.Context, s Socket, ev socketio.Event) {
			switch ev.Name {
			case "accessories-data":
				list, ok := decodeServices(ev.Args)
				if !ok {
					r.log.Debug("recorder: undecodable accessories-data")
					return
				}
				r.commit(r.applyServices(list, full))
				full = false
			case "accessory-control-failure":
				r.write(Record{Kind: KindEvent, Event: EventControlFailure,
					Data: map[string]any{"message": controlMessage(ev.Args)}})
			case "accessories-reload-required":
				full = true
				ectx, cancel := context.WithTimeout(ctx, r.opts.opTimeout)
				defer cancel()
				if err := s.Emit(ectx, "get-accessories"); err != nil {
					r.log.Debug("recorder: re-requesting accessories", "err", err)
				}
			}
		},
		poll: func(ctx context.Context) error {
			list, err := r.cfg.Source.Accessories(ctx)
			if err != nil {
				return err
			}
			r.commit(r.applyServices(list, true))
			return nil
		},
	}
}

// decodeServices reads accessories-data: an array of services (or, to be
// tolerant, one service object).
func decodeServices(args []json.RawMessage) ([]hbui.Accessory, bool) {
	if len(args) == 0 {
		return nil, false
	}
	raw := bytes.TrimSpace(args[0])
	if len(raw) > 0 && raw[0] == '{' {
		var one hbui.Accessory
		if err := json.Unmarshal(raw, &one); err != nil {
			return nil, false
		}
		return []hbui.Accessory{one}, true
	}
	var list []hbui.Accessory
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, false
	}
	return list, true
}

// controlMessage is the masked text of accessory-control-failure.
func controlMessage(args []json.RawMessage) string {
	if len(args) == 0 {
		return ""
	}
	var s string
	if err := json.Unmarshal(args[0], &s); err != nil {
		s = string(args[0])
	}
	return cut(hblog.MaskSecrets(hblog.StripANSI(s)), maxText)
}

// statusFeed follows /status.
func (r *recorder) statusFeed() *feed {
	return &feed{
		name:      "status",
		namespace: "/status",
		subscribe: func(ctx context.Context, s Socket) error { return s.Emit(ctx, "monitor-server-status") },
		handle: func(_ context.Context, _ Socket, ev socketio.Event) {
			if ev.Name != "homebridge-status" || len(ev.Args) == 0 {
				return
			}
			var m map[string]any
			if err := json.Unmarshal(ev.Args[0], &m); err != nil {
				return
			}
			r.commit(r.applyHBStatus(m))
		},
		poll: func(ctx context.Context) error {
			m, err := r.cfg.Source.HomebridgeStatus(ctx)
			if err != nil {
				return err
			}
			r.commit(r.applyHBStatus(m))
			return nil
		},
	}
}

// childBridgesFeed follows /child-bridges. After subscribing it asks for
// the current state, which may have changed while disconnected.
func (r *recorder) childBridgesFeed() *feed {
	return &feed{
		name:      "child-bridges",
		namespace: "/child-bridges",
		subscribe: func(ctx context.Context, s Socket) error {
			if err := s.Emit(ctx, "monitor-child-bridge-status"); err != nil {
				return err
			}
			actx, cancel := context.WithTimeout(ctx, r.opts.ackTimeout)
			defer cancel()
			args, err := s.EmitAck(actx, "get-homebridge-child-bridge-status")
			if err != nil {
				r.log.Debug("recorder: reading child bridges over socket", "err", err)
				return nil
			}
			r.commit(r.applyBridges(decodeBridges(args)))
			return nil
		},
		handle: func(_ context.Context, _ Socket, ev socketio.Event) {
			if ev.Name != "child-bridge-status-update" {
				return
			}
			r.commit(r.applyBridges(decodeBridges(ev.Args)))
		},
		poll: func(ctx context.Context) error {
			list, err := r.cfg.Source.ChildBridges(ctx)
			if err != nil {
				return err
			}
			r.commit(r.applyBridges(list))
			return nil
		},
	}
}

// decodeBridges reads bridge objects from event or ack arguments: each
// argument is a bridge object or an array of them.
func decodeBridges(args []json.RawMessage) []map[string]any {
	var out []map[string]any
	for _, a := range args {
		raw := bytes.TrimSpace(a)
		if len(raw) == 0 {
			continue
		}
		if raw[0] == '[' {
			var list []map[string]any
			if json.Unmarshal(raw, &list) == nil {
				out = append(out, list...)
			}
			continue
		}
		var m map[string]any
		if json.Unmarshal(raw, &m) == nil && m != nil {
			out = append(out, m)
		}
	}
	return out
}
