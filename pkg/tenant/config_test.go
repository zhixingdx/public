package tenant

import "testing"

func TestGet(t *testing.T) {
	for _, usePlatform := range []bool{false, true} {
		policy := &Config[string]{
			Platform: "shared", UsePlatform: usePlatform,
			PlatformTenants: []string{"opt-in"}, NonPlatformTenants: []string{"opt-out", "owner"},
			TenantConfigs: map[string]string{"owner": "private"},
		}
		for _, tc := range []struct {
			id     string
			source ConfigSource
			value  string
		}{
			{"owner", SourceTenant, "private"},
			{"opt-in", SourcePlatform, "shared"},
			{"opt-out", SourceNone, ""},
		} {
			got := policy.Get(tc.id)
			if got.Source != tc.source || got.Value != tc.value || got.Found != (tc.source != SourceNone) {
				t.Errorf("use_platform=%t tenant=%s: %+v", usePlatform, tc.id, got)
			}
		}
		_, found := policy.GetValue("unlisted")
		if found != usePlatform {
			t.Errorf("use_platform=%t unlisted: found=%t", usePlatform, found)
		}
	}
	var empty *Config[string]
	if empty.ShouldUsePlatform("a") {
		t.Fatal("absent policy allowed platform")
	}
	if got := empty.Get("a"); got.Found || got.Source != SourceNone {
		t.Errorf("absent config: %+v", got)
	}
}
