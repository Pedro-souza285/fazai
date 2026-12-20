package browser

import (
	"encoding/json"
	"testing"
)

func TestIPCWireStructJSON(t *testing.T) {
	tests := []struct {
		name  string
		value any
		want  string
	}{
		{"attach params", AttachParams{Version: 1}, `{"version":1}`},
		{"attach result", AttachResult{Token: "tok"}, `{"token":"tok"}`},
		{"poll params", PollParams{Token: "tok"}, `{"token":"tok"}`},
		{"empty poll result", PollResult{}, `{}`},
		{"reply error", ReplyParams{Token: "tok", ID: "id", Error: "no"}, `{"token":"tok","id":"id","error":"no"}`},
		{"reply result", ReplyParams{Token: "tok", ID: "id", Result: json.RawMessage(`{"text":"ok"}`)}, `{"token":"tok","id":"id","result":{"text":"ok"}}`},
		{"detach params", DetachParams{Token: "tok"}, `{"token":"tok"}`},
		{"status", StatusResult{Status: "down"}, `{"status":"down"}`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := json.Marshal(test.value)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != test.want {
				t.Fatalf("JSON = %s, want %s", got, test.want)
			}
		})
	}
}

func TestNativeMessageJSON(t *testing.T) {
	call := Message{
		Type:       "call",
		ID:         "call-1",
		Method:     "click",
		Args:       json.RawMessage(`{"snapshot_id":"s","ref":"@e1"}`),
		DeadlineMS: 123456789,
	}
	got, err := json.Marshal(call)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"type":"call","id":"call-1","method":"click","args":{"snapshot_id":"s","ref":"@e1"},"deadline_ms":123456789}`
	if string(got) != want {
		t.Fatalf("call JSON = %s, want %s", got, want)
	}

	got, err = json.Marshal(Message{Type: "cancel", ID: "call-1"})
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != `{"type":"cancel","id":"call-1"}` {
		t.Fatalf("cancel JSON = %s", got)
	}

	got, err = json.Marshal(Message{Type: "ready", Version: 1})
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != `{"type":"ready","version":1}` {
		t.Fatalf("ready JSON = %s", got)
	}
}
