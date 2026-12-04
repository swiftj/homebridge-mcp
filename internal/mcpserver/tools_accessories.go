package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/swiftj/homebridge-mcp/internal/hbui"
)

// accessoryFilter is the list_accessories filters, shared later by tools that
// pick accessories the same way (accessory-select.ts in the reference).
type accessoryFilter struct {
	Room                string `json:"room,omitempty"`
	Type                string `json:"type,omitempty"`
	Manufacturer        string `json:"manufacturer,omitempty"`
	ExcludeManufacturer string `json:"excludeManufacturer,omitempty"`
	Name                string `json:"name,omitempty"`
}

// accessoryFilterProperties are the JSON Schema properties of accessoryFilter.
var accessoryFilterProperties = map[string]any{
	"room":                described(stringSchema, "Filter by room name (case-insensitive)"),
	"type":                described(stringSchema, "Filter by accessory type (e.g. 'Lightbulb', 'Switch', 'Thermostat')"),
	"manufacturer":        described(stringSchema, "Filter by manufacturer (case-insensitive, contains match)"),
	"excludeManufacturer": described(stringSchema, "Exclude accessories from this manufacturer (case-insensitive, contains match)"),
	"name":                described(stringSchema, "Filter by service name (case-insensitive, contains match)"),
}

// uniqueIDProperty is the uniqueId argument of the accessory tools.
var uniqueIDProperty = map[string]any{
	"type":        "string",
	"minLength":   1,
	"description": "The unique identifier of the accessory",
}

// selectAccessories fetches the accessories and applies f. Rooms come from
// the Homebridge UI layout, fetched only when f.Room is set and alongside the
// accessories. An unknown room returns a message for the user (notFound) and
// no error.
func selectAccessories(ctx context.Context, hb Homebridge, f accessoryFilter) (accessories []hbui.Accessory, notFound string, err error) {
	var (
		layout    []hbui.Room
		layoutErr error
		done      = make(chan struct{})
	)
	if f.Room != "" {
		go func() {
			defer close(done)
			layout, layoutErr = hb.AccessoryLayout(ctx)
		}()
	} else {
		close(done)
	}
	all, err := hb.Accessories(ctx)
	<-done
	if err != nil {
		return nil, "", err
	}
	if layoutErr != nil {
		return nil, "", layoutErr
	}

	accessories = all
	if f.Room != "" {
		room := strings.ToLower(f.Room)
		var matched *hbui.Room
		names := make([]string, 0, len(layout))
		for i := range layout {
			names = append(names, layout[i].Name)
			if matched == nil && strings.ToLower(layout[i].Name) == room {
				matched = &layout[i]
			}
		}
		if matched == nil {
			return nil, fmt.Sprintf("Room not found: \"%s\". Available rooms: %s", f.Room, strings.Join(names, ", ")), nil
		}
		inRoom := make(map[string]bool, len(matched.Services))
		for _, svc := range matched.Services {
			inRoom[svc.UniqueID] = true
		}
		accessories = keep(accessories, func(a hbui.Accessory) bool { return inRoom[a.UniqueID] })
	}
	if f.Type != "" {
		t := strings.ToLower(f.Type)
		accessories = keep(accessories, func(a hbui.Accessory) bool { return strings.ToLower(a.Type) == t })
	}
	if f.Manufacturer != "" {
		m := strings.ToLower(f.Manufacturer)
		accessories = keep(accessories, func(a hbui.Accessory) bool {
			mfr, ok := infoString(a, "Manufacturer")
			return ok && strings.Contains(strings.ToLower(mfr), m)
		})
	}
	if f.ExcludeManufacturer != "" {
		m := strings.ToLower(f.ExcludeManufacturer)
		accessories = keep(accessories, func(a hbui.Accessory) bool {
			mfr, ok := infoString(a, "Manufacturer")
			return !ok || !strings.Contains(strings.ToLower(mfr), m)
		})
	}
	if f.Name != "" {
		n := strings.ToLower(f.Name)
		accessories = keep(accessories, func(a hbui.Accessory) bool { return strings.Contains(strings.ToLower(a.ServiceName), n) })
	}
	return accessories, "", nil
}

func keep(in []hbui.Accessory, ok func(hbui.Accessory) bool) []hbui.Accessory {
	out := make([]hbui.Accessory, 0, len(in))
	for _, a := range in {
		if ok(a) {
			out = append(out, a)
		}
	}
	return out
}

// infoString is a string field of the accessory information.
func infoString(a hbui.Accessory, key string) (string, bool) {
	s, ok := a.AccessoryInformation[key].(string)
	return s, ok
}

// infoValue is accessoryInformation?.[key] ?? null for a field the output
// schema types as a string: a non-string value is printed, so an odd UI
// answer cannot fail the schema and turn into a protocol error.
func infoValue(a hbui.Accessory, key string) *string {
	v, ok := a.AccessoryInformation[key]
	if !ok || v == nil {
		return nil
	}
	if s, ok := v.(string); ok {
		return &s
	}
	s := fmt.Sprint(v)
	return &s
}

// accessorySummary is one entry of list_accessories.
type accessorySummary struct {
	UniqueID     string         `json:"uniqueId"`
	ServiceName  string         `json:"serviceName"`
	Type         string         `json:"type"`
	Manufacturer *string        `json:"manufacturer"`
	Model        *string        `json:"model"`
	Values       map[string]any `json:"values"`
}

type accessoryList struct {
	Accessories []accessorySummary `json:"accessories"`
}

func compactAccessory(a hbui.Accessory) accessorySummary {
	values := a.Values
	if values == nil {
		values = map[string]any{}
	}
	return accessorySummary{
		UniqueID:     a.UniqueID,
		ServiceName:  a.ServiceName,
		Type:         a.Type,
		Manufacturer: infoValue(a, "Manufacturer"),
		Model:        infoValue(a, "Model"),
		Values:       values,
	}
}

var accessoryListSchema = objectSchema(map[string]any{
	"accessories": map[string]any{
		"type": "array",
		"items": objectSchema(map[string]any{
			"uniqueId":     stringSchema,
			"serviceName":  nullableStringSchema,
			"type":         nullableStringSchema,
			"manufacturer": nullableStringSchema,
			"model":        nullableStringSchema,
			"values":       anyObjectSchema,
		}, "uniqueId"),
	},
}, "accessories")

var accessorySchema = objectSchema(map[string]any{
	"uniqueId":             stringSchema,
	"serviceName":          nullableStringSchema,
	"type":                 nullableStringSchema,
	"accessoryInformation": anyObjectSchema,
	"serviceCharacteristics": map[string]any{
		"type":  "array",
		"items": objectSchema(map[string]any{"type": stringSchema}, "type"),
	},
	"values": anyObjectSchema,
})

// accessoryObject is a as a JSON object, for structured content: the whole
// object the UI sent when there is one, else the typed fields.
func accessoryObject(a hbui.Accessory) (map[string]any, error) {
	if a.Raw != nil {
		return a.Raw, nil
	}
	raw, err := json.Marshal(a)
	if err != nil {
		return nil, err
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, err
	}
	return m, nil
}

type accessoryInput struct {
	UniqueID string `json:"uniqueId"`
}

func registerAccessoryTools(s *mcp.Server, hb Homebridge) {
	addTool(s, toolSpec{
		Name:  "list_accessories",
		Title: "List accessories",
		Description: "List Homebridge accessories (one entry per service) with uniqueId, serviceName, type, manufacturer, model and current values " +
			"(On, Brightness, CurrentTemperature, ...). Filters combine; with none, every accessory is returned. An unknown room is an error that lists the rooms. " +
			"Start here to find the uniqueId for get_accessory, set_accessory, set_accessories or get_accessory_history. " +
			"get_cached_accessories shows Homebridge's on-disk cache instead of live state.",
		Hints:  readOnly,
		Input:  objectSchema(accessoryFilterProperties),
		Output: accessoryListSchema,
	}, handle("listing accessories", func(ctx context.Context, _ *mcp.CallToolRequest, f accessoryFilter) (*mcp.CallToolResult, accessoryList, error) {
		selected, notFound, err := selectAccessories(ctx, hb, f)
		if err != nil {
			return nil, accessoryList{}, err
		}
		if notFound != "" {
			return errorResult(notFound), accessoryList{}, nil
		}
		list := accessoryList{Accessories: make([]accessorySummary, 0, len(selected))}
		for _, a := range selected {
			list.Accessories = append(list.Accessories, compactAccessory(a))
		}
		// The text block is the bare array, as in the reference.
		res, err := structuredText(list.Accessories)
		return res, list, err
	}))

	addTool(s, toolSpec{
		Name:  "get_accessory",
		Title: "Get accessory",
		Description: "Get one accessory by uniqueId with every characteristic: its value, format, unit, min/max/step, valid values and whether it is writable, " +
			"plus the accessory information (manufacturer, model, firmware). Read it before set_accessory to see which characteristicTypes and values it accepts. " +
			"Use list_accessories first to find the uniqueId; an unknown uniqueId returns an error.",
		Hints:  readOnly,
		Input:  objectSchema(map[string]any{"uniqueId": uniqueIDProperty}, "uniqueId"),
		Output: accessorySchema,
	}, handle("getting accessory", func(ctx context.Context, _ *mcp.CallToolRequest, in accessoryInput) (*mcp.CallToolResult, map[string]any, error) {
		a, err := hb.Accessory(ctx, in.UniqueID)
		if err != nil {
			return nil, nil, err
		}
		out, err := accessoryObject(a)
		if err != nil {
			return nil, nil, err
		}
		res, err := structuredText(out)
		return res, out, err
	}))
}
