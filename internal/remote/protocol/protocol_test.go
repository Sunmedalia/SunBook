package protocol

import (
	"encoding/json"
	"testing"

	"sunbook/internal/workspace"
)

func TestAuthHelloBackwardCompatibleCapabilities(t *testing.T) {
	// Legacy server response omitting capabilities must unmarshal cleanly on v1.
	legacyResp := `{"protocolVersion":1,"serverVersion":"0.5.7","serverBuildID":"0.5.7","os":"linux","arch":"amd64","home":"/home/u","shell":"/bin/bash","hostname":"box","pid":123}`
	var res AuthHelloResult
	if err := json.Unmarshal([]byte(legacyResp), &res); err != nil {
		t.Fatalf("unmarshal legacy AuthHelloResult: %v", err)
	}
	if res.ProtocolVersion != ProtocolVersion || len(res.Capabilities) != 0 {
		t.Fatalf("unexpected legacy result: %+v", res)
	}

	// New client hello params carrying capabilities must remain valid JSON for old servers ignoring extra fields.
	params := AuthHelloParams{
		ProtocolVersion: ProtocolVersion,
		ClientBuildID:   "0.5.8",
		Token:           "secret",
		Capabilities:    []string{CapWatchV1, CapNetDialV1, CapNetPortsV1},
	}
	raw, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}
	var legacyServerView struct {
		ProtocolVersion int    `json:"protocolVersion"`
		ClientBuildID   string `json:"clientBuildID"`
		Token           string `json:"token"`
	}
	if err := json.Unmarshal(raw, &legacyServerView); err != nil {
		t.Fatalf("legacy server unmarshal failed: %v", err)
	}
	if legacyServerView.ProtocolVersion != 1 || legacyServerView.Token != "secret" {
		t.Fatalf("unexpected legacy server view: %+v", legacyServerView)
	}
}

func TestWatchAndPortsPayloadRoundTrip(t *testing.T) {
	note := WatchEventsNotification{
		Seq: 7,
		Events: []WatchWireEvent{
			{Path: "/srv/app/main.go", Op: workspace.WatchCreate | workspace.WatchWrite, Kind: workspace.WatchEntryRegular},
			{Path: "/srv/app/old.go", Op: workspace.WatchRemove, Kind: workspace.WatchEntryMissing},
		},
		Degraded: true,
	}
	data, err := json.Marshal(note)
	if err != nil {
		t.Fatal(err)
	}
	var got WatchEventsNotification
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if got.Seq != 7 || !got.Degraded || len(got.Events) != 2 || got.Events[0].Kind != workspace.WatchEntryRegular || got.Events[1].Kind != workspace.WatchEntryMissing {
		t.Fatalf("unexpected WatchEventsNotification round-trip: %+v", got)
	}
}
