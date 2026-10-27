package config_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"infra-mail-hooks/internal/config"
	"infra-mail-hooks/tests/testutil"
)

func writeConsumerConfig(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "consumers.json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoadConsumersRoutesByOriginAndResolvesTokens(t *testing.T) {
	path := writeConsumerConfig(t, `{
		"consumers": [
			{"id":"2pm-web","route":"http://2pm-web:8081/api/email-events","tokenEnv":"2PM_WEB_BEARER_AUTH_TOKEN"},
			{"id":"other-app","route":"https://other-app/events","tokenEnv":"OTHER_APP_TOKEN"}
		]
	}`)
	lookup := testutil.Lookup(map[string]string{
		"2PM_WEB_BEARER_AUTH_TOKEN": "web-secret",
		"OTHER_APP_TOKEN":           "other-secret",
	})
	consumers, err := config.LoadConsumers(path, lookup)
	if err != nil {
		t.Fatal(err)
	}
	if len(consumers) != 2 || consumers[0].ID != "2pm-web" ||
		consumers[0].Route != "http://2pm-web:8081/api/email-events" ||
		consumers[0].Token != "web-secret" || consumers[1].Token != "other-secret" {
		t.Fatalf("unexpected consumers: %+v", consumers)
	}
}

func TestLoadConsumersRejectsInvalidDocuments(t *testing.T) {
	for _, test := range []struct {
		name string
		body string
		env  map[string]string
	}{
		{name: "malformed", body: `{`, env: map[string]string{}},
		{name: "unknown field", body: `{"consumers":[{"id":"2pm-web","route":"http://web/events","tokenEnv":"TOKEN","token":"secret"}]}`, env: map[string]string{"TOKEN": "secret"}},
		{name: "multiple documents", body: `{"consumers":[]} {}`, env: map[string]string{}},
		{name: "empty", body: `{"consumers":[]}`, env: map[string]string{}},
		{name: "missing id", body: `{"consumers":[{"route":"http://web/events","tokenEnv":"TOKEN"}]}`, env: map[string]string{"TOKEN": "secret"}},
		{name: "duplicate id", body: `{"consumers":[{"id":"web","route":"http://web/events","tokenEnv":"TOKEN"},{"id":"web","route":"http://other/events","tokenEnv":"TOKEN"}]}`, env: map[string]string{"TOKEN": "secret"}},
		{name: "relative route", body: `{"consumers":[{"id":"web","route":"/events","tokenEnv":"TOKEN"}]}`, env: map[string]string{"TOKEN": "secret"}},
		{name: "credentialed route", body: `{"consumers":[{"id":"web","route":"http://user:password@web/events","tokenEnv":"TOKEN"}]}`, env: map[string]string{"TOKEN": "secret"}},
		{name: "missing token env name", body: `{"consumers":[{"id":"web","route":"http://web/events"}]}`, env: map[string]string{}},
		{name: "missing token", body: `{"consumers":[{"id":"web","route":"http://web/events","tokenEnv":"TOKEN"}]}`, env: map[string]string{}},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := config.LoadConsumers(writeConsumerConfig(t, test.body), testutil.Lookup(test.env))
			if err == nil {
				t.Fatal("invalid consumer config accepted")
			}
			if strings.Contains(err.Error(), "password") || strings.Contains(err.Error(), `"secret"`) {
				t.Fatalf("error leaked a credential: %v", err)
			}
		})
	}
}

func TestHelmConsumerConfigMatchesDecoder(t *testing.T) {
	helm, err := exec.LookPath("helm")
	if err != nil {
		t.Skip("helm is not installed")
	}
	command := exec.Command(
		helm, "template", "infra-mail-hooks", "helm-charts/infra-mail-hooks",
		"--namespace", "mail", "--show-only", "templates/consumers.yaml",
	)
	command.Dir = filepath.Clean("../..")
	rendered, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("helm template: %v\n%s", err, rendered)
	}
	_, block, found := strings.Cut(string(rendered), "consumers.json: |")
	if !found {
		t.Fatalf("consumers.json missing from ConfigMap:\n%s", rendered)
	}
	var document strings.Builder
	for line := range strings.Lines(block) {
		if strings.HasPrefix(line, "---") {
			break
		}
		document.WriteString(strings.TrimPrefix(line, "    "))
	}
	path := writeConsumerConfig(t, document.String())
	consumers, err := config.LoadConsumers(path, testutil.Lookup(map[string]string{
		"2PM_WEB_BEARER_AUTH_TOKEN": "test-token",
	}))
	if err != nil {
		t.Fatalf("rendered consumer config: %v", err)
	}
	if len(consumers) != 1 || consumers[0].ID != "2pm-web" ||
		consumers[0].Route != "http://x-2pm-web.2pm-web.svc.cluster.local:8081/api/email-events" ||
		consumers[0].TokenEnv != "2PM_WEB_BEARER_AUTH_TOKEN" || consumers[0].Token != "test-token" {
		t.Fatalf("unexpected rendered consumers: %+v", consumers)
	}
}

func TestLoadConsumersRejectsUnreadableConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing.json")
	if _, err := config.LoadConsumers(path, testutil.Lookup(nil)); err == nil {
		t.Fatal("missing config accepted")
	}
}
