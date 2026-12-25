package config

import "testing"

func env(values map[string]string) Lookup {
	return func(name string) string { return values[name] }
}

func TestListenAddr(t *testing.T) {
	tests := map[string]struct {
		value, want string
		wantErr     bool
	}{
		"default":        {"", "127.0.0.1:8080", false},
		"ipv4 loopback":  {"127.0.0.1:9000", "127.0.0.1:9000", false},
		"ipv6 loopback":  {"[::1]:9000", "[::1]:9000", false},
		"all interfaces": {"0.0.0.0:8080", "", true},
		"empty host":     {":8080", "", true},
		"hostname":       {"localhost:8080", "", true},
		"public address": {"203.0.113.1:8080", "", true},
		"missing port":   {"127.0.0.1", "", true},
		"bad port":       {"127.0.0.1:99999", "", true},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			got, err := ListenAddr(env(map[string]string{"ADDR": tt.value}), "ADDR", "127.0.0.1:8080")
			if (err != nil) != tt.wantErr || got != tt.want {
				t.Fatalf("got %q, %v; want %q, error %v", got, err, tt.want, tt.wantErr)
			}
		})
	}
}

func TestWebURL(t *testing.T) {
	for value, ok := range map[string]bool{
		"https://dbshift.example.com":  true,
		"http://127.0.0.1:3000":        true,
		"http://localhost:3000":        true,
		"http://dbshift.example.com":   false,
		"http://127.0.0.1.example.com": false,
		"https://user:pw@example.com":  false,
		"ftp://127.0.0.1":              false,
		"127.0.0.1:3000":               false,
		"":                             false,
	} {
		if _, err := WebURL(env(map[string]string{"URL": value}), "URL"); (err == nil) != ok {
			t.Errorf("%q: %v", value, err)
		}
	}
}
