package adapter

import "testing"

func TestRegisteredAdaptersKeepProviderDifferences(t *testing.T) {
	for _, tc := range []struct {
		name, ownHook, otherHook string
	}{
		{"codex", "Interrupt", "StopFailure"},
		{"claude", "StopFailure", "Interrupt"},
	} {
		a, ok := Get(tc.name)
		if !ok {
			t.Fatalf("missing adapter %s", tc.name)
		}
		hooks := a.Hooks("/tmp/agentmate")["hooks"].(map[string]any)
		if _, ok := hooks[tc.ownHook]; !ok {
			t.Errorf("%s missing %s hook", tc.name, tc.ownHook)
		}
		if _, ok := hooks[tc.otherHook]; ok {
			t.Errorf("%s installed foreign hook %s", tc.name, tc.otherHook)
		}
		if event, ok := a.MapEvent(Payload{SessionID: "s", HookEventName: tc.ownHook}); !ok || event.Provider != tc.name {
			t.Errorf("%s did not map its hook: %+v, %v", tc.name, event, ok)
		}
		if _, ok := a.MapEvent(Payload{SessionID: "s", HookEventName: tc.otherHook}); ok {
			t.Errorf("%s mapped foreign hook %s", tc.name, tc.otherHook)
		}
	}
	if _, ok := Get("unknown"); ok {
		t.Fatal("unknown provider registered")
	}
}
