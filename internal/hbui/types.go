// Package hbui is a client for the REST API of the Homebridge UI
// (homebridge-config-ui-x), the web interface installed alongside Homebridge.
package hbui

import (
	"encoding/json"
	"fmt"
	"regexp"
)

// Accessory is one service of a Homebridge accessory as GET /api/accessories
// reports it. Only the fields this server reads are typed; Raw keeps the whole
// object so tools can pass through fields added by newer UI versions.
type Accessory struct {
	UniqueID               string               `json:"uniqueId"`
	ServiceName            string               `json:"serviceName"`
	Type                   string               `json:"type"`
	AccessoryInformation   map[string]any       `json:"accessoryInformation,omitempty"`
	ServiceCharacteristics []CharacteristicInfo `json:"serviceCharacteristics,omitempty"`
	Values                 map[string]any       `json:"values,omitempty"`
	// Raw is the whole object as the UI sent it, set when the accessory was
	// decoded from JSON.
	Raw map[string]any `json:"-"`
}

// UnmarshalJSON decodes the typed fields and keeps the whole object in Raw.
func (a *Accessory) UnmarshalJSON(data []byte) error {
	type plain Accessory
	var p plain
	if err := json.Unmarshal(data, &p); err != nil {
		return err
	}
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	*a = Accessory(p)
	a.Raw = raw
	return nil
}

// CharacteristicInfo is a characteristic's metadata as the UI reports it.
type CharacteristicInfo struct {
	Type        string    `json:"type"`
	Value       any       `json:"value"`
	Format      string    `json:"format,omitempty"`
	CanWrite    *bool     `json:"canWrite,omitempty"`
	MinValue    *float64  `json:"minValue,omitempty"`
	MaxValue    *float64  `json:"maxValue,omitempty"`
	MinStep     *float64  `json:"minStep,omitempty"`
	MaxLen      *int      `json:"maxLen,omitempty"`
	ValidValues []float64 `json:"validValues,omitempty"`
	Description string    `json:"description,omitempty"`
	Unit        string    `json:"unit,omitempty"`
}

// Room is one room of GET /api/accessories/layout (the UI's own layout, not HomeKit's).
type Room struct {
	Name     string `json:"name"`
	Services []struct {
		UniqueID   string `json:"uniqueId"`
		CustomName string `json:"customName,omitempty"`
	} `json:"services"`
}

// LogTail is the end of the Homebridge log.
type LogTail struct {
	// Text is the last bytes of the log, decoded as UTF-8. When Truncated it
	// may start mid-line.
	Text string
	// Truncated reports that the log was longer than the bytes kept.
	Truncated bool
}

// SystemMetric names one of the UI's host metric routes, GET /api/status/<metric>.
type SystemMetric string

// The host metric routes.
const (
	MetricCPU     SystemMetric = "cpu"
	MetricRAM     SystemMetric = "ram"
	MetricNetwork SystemMetric = "network"
	MetricUptime  SystemMetric = "uptime"
	// MetricHomebridgeVersion is the Homebridge package as the UI sees it:
	// {name, installedVersion, latestVersion, updateAvailable, ...}.
	MetricHomebridgeVersion SystemMetric = "homebridge-version"
)

// APIError is a non-2xx answer from the Homebridge UI.
type APIError struct {
	Status int
	Method string
	Path   string
	// Body is the response body, cut to a bounded length.
	Body string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("Homebridge API error %d %s %s: %s", e.Status, e.Method, e.Path, e.Body)
}

var missingRouteBody = regexp.MustCompile(`Cannot (GET|POST|PUT|PATCH|DELETE) |^\s*<`)

// MissingRoute reports that the UI has no such route at all (NestJS answers
// "Cannot GET /api/…"), as opposed to a 404 from an existing route such as
// "accessory not found". It tells an older or differently configured UI
// apart from a real failure.
func (e *APIError) MissingRoute() bool {
	return e.Status == 404 && missingRouteBody.MatchString(e.Body)
}

// UnsupportedError says the running Homebridge UI does not offer something a
// tool needs, for example the log route on an install without hb-service.
// Clients see its message as is.
type UnsupportedError struct {
	Feature string
	Method  string
	Path    string
}

func (e *UnsupportedError) Error() string {
	return fmt.Sprintf("%s is not available: this Homebridge UI has no %s %s", e.Feature, e.Method, e.Path)
}
