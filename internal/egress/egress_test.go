package egress

import (
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakePodman puts a podman script on PATH. It logs its args, one call per
// line, to the returned file and then runs body.
func fakePodman(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	log := filepath.Join(dir, "calls")
	script := "#!/bin/sh\necho \"$*\" >>" + log + "\n" + body
	if err := os.WriteFile(filepath.Join(dir, "podman"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	return log
}

func calls(t *testing.T, log string) []string {
	t.Helper()
	b, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(b)), "\n")
}

func testHolder(t *testing.T, network []string) Holder {
	return Holder{Name: "stillsuit-h", SessionLabel: "stillsuit.session=s1", NetworkArgs: network,
		Resolver: netip.MustParseAddrPort("169.254.1.1:53"), PolicyDir: t.TempDir(), LogDir: "/l"}
}

func TestStartArgsPerPlatform(t *testing.T) {
	const common = "run -d --pull=missing --name stillsuit-h --label stillsuit.role=egress-filter --label stillsuit.session=s1 " +
		"--userns=keep-id:uid=65532,gid=65532 --cap-drop=ALL --cap-add=NET_ADMIN --security-opt no-new-privileges --read-only --http-proxy=false "
	const tail = "-v POLICY:/app/policy:ro -v /l:/app/log " +
		"-e FILTER_MODE=dns-strict -e ENFORCE_FLOOR=block -e POLICY_PATH=/app/policy/policy.yaml -e DNS_UPSTREAMS=169.254.1.1:53 " +
		"-e LOG_FILE=/app/log/g0efilter.log -e DECISION_LOG_FILE=/app/log/decisions.jsonl " +
		"-e NOTIFICATION_URLS= -e OTEL_EXPORTER_OTLP_ENDPOINT= -e OTEL_EXPORTER_OTLP_LOGS_ENDPOINT= -e KUBE_EVENTS= " + image
	cases := map[string][]string{
		"linux": {"--network", "pasta:-4", "--add-host", "host.containers.internal:169.254.1.2"},
		"macos": nil,
	}
	for name, network := range cases {
		log := fakePodman(t, "")
		h := testHolder(t, network)
		if err := h.Start(t.Context(), []Entry{{Host: "a.test"}}); err != nil {
			t.Fatal(err)
		}
		want := common
		for _, a := range network {
			want += a + " "
		}
		want += strings.Replace(tail, "POLICY", h.PolicyDir, 1)
		if got := calls(t, log); len(got) != 1 || got[0] != want {
			t.Errorf("%s: calls\n%q\nwant\n%q", name, got, want)
		}
		fi, err := os.Stat(filepath.Join(h.PolicyDir, "policy.yaml"))
		if err != nil || fi.Mode().Perm() != 0o600 {
			t.Errorf("%s: policy file %v %v", name, fi, err)
		}
		if ents, _ := os.ReadDir(h.PolicyDir); len(ents) != 1 {
			t.Errorf("%s: policy dir holds %v", name, ents)
		}
	}
}

func TestPolicyContent(t *testing.T) {
	got := string(policyContent([]Entry{
		{Host: "a.test"}, {Host: "b.test", Port: 22}, {Host: "10.1.2.3"}, {Host: "10.1.2.4", Port: 443},
	}))
	want := `{
  "allowlist": {
    "ips": [
      "10.1.2.3",
      "tcp/10.1.2.4:443"
    ],
    "domains": [
      "a.test",
      "tcp/b.test:22"
    ]
  }
}
`
	if got != want {
		t.Errorf("policy\n%s\nwant\n%s", got, want)
	}
}

func TestStartPullFails(t *testing.T) {
	fakePodman(t, "echo 'Error: initializing source: pinging container registry' >&2; exit 125")
	err := testHolder(t, nil).Start(t.Context(), nil)
	if err == nil || !strings.Contains(err.Error(), "pinging container registry") {
		t.Errorf("err %v", err)
	}
}

func TestReady(t *testing.T) {
	// The health check fails twice, then passes.
	dir := t.TempDir()
	log := fakePodman(t, `n=$(cat `+dir+`/n 2>/dev/null || echo 0); echo $((n+1)) >`+dir+`/n; [ "$n" -ge 2 ]`)
	h := testHolder(t, nil)
	if err := h.Ready(t.Context(), time.Now().Add(5*time.Second)); err != nil {
		t.Fatal(err)
	}
	got := calls(t, log)
	if len(got) != 3 || got[2] != "exec stillsuit-h /app/g0efilter healthcheck" {
		t.Errorf("calls %q", got)
	}
}

func TestReadyTimeout(t *testing.T) {
	fakePodman(t, "echo 'Error: container state improper' >&2; exit 125")
	start := time.Now()
	err := testHolder(t, nil).Ready(t.Context(), start.Add(300*time.Millisecond))
	if err == nil || !strings.Contains(err.Error(), "not ready") || !strings.Contains(err.Error(), "podman exec") {
		t.Errorf("err %v", err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("took %v", d)
	}
}

func TestReadyHangs(t *testing.T) {
	fakePodman(t, "sleep 5")
	start := time.Now()
	if err := testHolder(t, nil).Ready(t.Context(), start.Add(300*time.Millisecond)); err == nil {
		t.Error("no error")
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("took %v", d)
	}
}

func TestApply(t *testing.T) {
	log := fakePodman(t, "")
	h := testHolder(t, nil)
	if err := h.Apply(t.Context(), []Entry{{Host: "new.test", Port: 8080}}); err != nil {
		t.Fatal(err)
	}
	if got := calls(t, log); len(got) != 1 || got[0] != "kill --signal HUP stillsuit-h" {
		t.Errorf("calls %q", got)
	}
	b, _ := os.ReadFile(filepath.Join(h.PolicyDir, "policy.yaml"))
	if !strings.Contains(string(b), `"tcp/new.test:8080"`) {
		t.Errorf("policy %s", b)
	}
}
