package instance

import (
	"strings"
	"testing"
)

func TestNotifierDestinationPattern(t *testing.T) {
	body := `{"version":1,"actor":"example","commands":[` +
		`{"name":"chat","kind":"notify","command":["notify-chat"],"destination_pattern":"#checkout(-[a-z]+)?"},` +
		`{"name":"open","kind":"notify","command":["notify-open"]}]}`
	cfg, err := ParseWith([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	registry, err := cfg.LoopPolicy(nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, ok := range []string{"#checkout", "#checkout-oncall"} {
		if err := registry.ValidateNotifier("chat", ok); err != nil {
			t.Errorf("chat rejected %q: %v", ok, err)
		}
		if _, err := registry.ResolveNotifier("chat", ok); err != nil {
			t.Errorf("chat did not resolve %q: %v", ok, err)
		}
	}
	for _, bad := range []string{"#payments", "x#checkout", "#checkout-oncall\n", "https://example.com/hook"} {
		if err := registry.ValidateNotifier("chat", bad); err == nil || !strings.Contains(err.Error(), "does not accept destination") {
			t.Errorf("chat accepted %q: %v", bad, err)
		}
		if _, err := registry.ResolveNotifier("chat", bad); err == nil {
			t.Errorf("chat resolved %q", bad)
		}
	}
	if err := registry.ValidateNotifier("open", "anything at all"); err != nil {
		t.Errorf("notifier without destination_pattern rejected a destination: %v", err)
	}
}

func TestNotifierDestinationPatternIsRejectedOffNotifiers(t *testing.T) {
	for name, command := range map[string]string{
		"intake":  `{"name":"feed","kind":"intake","command":["feed"],"destination_pattern":"x"}`,
		"invalid": `{"name":"chat","kind":"notify","command":["chat"],"destination_pattern":"("}`,
	} {
		cfg, err := ParseWith([]byte(`{"version":1,"actor":"example","commands":[` + command + `]}`))
		if err == nil {
			_, err = cfg.LoopPolicy(nil)
		}
		if err == nil || !strings.Contains(err.Error(), "destination_pattern") {
			t.Errorf("%s: accepted %s: %v", name, command, err)
		}
	}
}

func TestNotifierDestinationRefusesWhatASourceParamRefuses(t *testing.T) {
	body := `{"version":1,"actor":"example","commands":[` +
		`{"name":"feed","kind":"intake","command":["feed"],"params":[{"name":"set","pattern":".+"}]},` +
		`{"name":"hook","kind":"notify","command":["notify-hook"]}]}`
	cfg, err := ParseWith([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	secrets := []string{"example-file-secret"}
	registry, err := cfg.LoopPolicy(func(value string) string {
		for _, secret := range secrets {
			value = strings.ReplaceAll(value, secret, "[redacted]")
		}
		return value
	})
	if err != nil {
		t.Fatal(err)
	}
	for name, value := range map[string]string{
		"tokenised webhook URL": "https://hooks.example.com/services/ghs_" + strings.Repeat("a", 30),
		"run token":             "https://hooks.example.com/mrt_R1_" + strings.Repeat("b", 43),
		"secret-file value":     "https://hooks.example.com/services/example-file-secret",
	} {
		if err := registry.ValidateLoop("default", "watch", "intake", "feed", map[string]string{"set": value}); err == nil || !strings.Contains(err.Error(), "invalid parameter set") {
			t.Errorf("%s: source param accepted: %v", name, err)
		}
		err := registry.ValidateNotifier("hook", value)
		if err == nil || err.Error() != "notifier hook has an invalid destination" {
			t.Errorf("%s: destination accepted: %v", name, err)
		}
		if _, resolveErr := registry.ResolveNotifier("hook", value); resolveErr == nil || resolveErr.Error() != err.Error() {
			t.Errorf("%s: resolved with %v", name, resolveErr)
		}
	}
	later := "https://hooks.example.com/services/example-rotated-secret"
	if err := registry.ValidateNotifier("hook", later); err != nil {
		t.Fatalf("plain destination refused: %v", err)
	}
	secrets = append(secrets, "example-rotated-secret")
	if _, err := registry.ResolveNotifier("hook", later); err == nil || strings.Contains(err.Error(), later) {
		t.Errorf("resolved a destination that became credential-shaped: %v", err)
	}
}
