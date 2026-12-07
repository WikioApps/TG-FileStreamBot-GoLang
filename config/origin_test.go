package config

import "testing"

func TestPublicOrigin(t *testing.T) {
	env := map[string]string{"RENDER_EXTERNAL_URL": "https://from-render.example", "KOYEB_PUBLIC_DOMAIN": "koyeb.example"}
	get := func(k string) string { return env[k] }
	for _, tc := range []struct{ in, want string }{
		{"owned.example/", "https://owned.example"}, {"http://localhost:8080", "http://localhost:8080"},
		{"", "https://from-render.example"}, {"https://example.com/proxy/", "https://example.com/proxy"},
	} {
		if got, err := publicOrigin(tc.in, get); err != nil || got != tc.want {
			t.Fatalf("%q -> %q, %v", tc.in, got, err)
		}
	}
	delete(env, "RENDER_EXTERNAL_URL")
	if got, _ := publicOrigin("", get); got != "https://koyeb.example" {
		t.Fatal(got)
	}
	for _, bad := range []string{"ftp://h", "https://user:pass@h", "https://h?q=1", "https://h/#x", "https://h?", "https://h/#", "http://"} {
		if _, err := publicOrigin(bad, get); err == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
}
