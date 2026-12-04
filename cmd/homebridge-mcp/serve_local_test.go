package main

import "testing"

func TestUIIsLocal(t *testing.T) {
	for url, want := range map[string]bool{
		"http://127.0.0.1:8581":         true,
		"http://localhost:8581":         true,
		"https://LOCALHOST":             true,
		"http://[::1]:8581":             true,
		"http://127.0.0.2:8581":         true,
		"http://192.168.1.10:8581":      false,
		"http://homebridge.local:8581":  false,
		"http://localhost.evil.example": false,
		"::bad":                         false,
	} {
		if got := uiIsLocal(url); got != want {
			t.Errorf("uiIsLocal(%q) = %v, want %v", url, got, want)
		}
	}
}
