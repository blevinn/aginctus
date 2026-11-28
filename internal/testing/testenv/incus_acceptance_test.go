package testenv

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/blevinn/aginctus/internal/filestate"
)

type acceptanceFake struct {
	*fakeIncusVMClient
	missingLiveVolume bool
	lingeringVolume   bool
	badProbe          bool
	badNestedProbe    bool
	payloadBytes      []byte
	badPayload        bool
	badScenario       bool
	assertionLine     string
	scenarioStarted   bool
	createUncertain   bool
	changeForeign     bool
	commands          [][]string
	volumeQueries     int
}

func (c *acceptanceFake) Create(ctx context.Context, p IncusInstancePlan) error {
	if err := c.fakeIncusVMClient.Create(ctx, p); err != nil {
		return err
	}
	if c.createUncertain {
		return errors.New("synthetic-private-daemon-error")
	}
	return nil
}

func (c *acceptanceFake) ExecGuest(_ context.Context, _ string, argv []string) (VMExecResult, error) {
	c.commands = append(c.commands, argv)
	if len(argv) == 1 && argv[0] == incusAgentProbeExecutable {
		if c.badProbe {
			return VMExecResult{Stdout: "synthetic-private-guest-output"}, nil
		}
		return VMExecResult{}, nil
	}
	if len(argv) == 1 && argv[0] == "/run/current-system/sw/bin/aginctus-testenv-kvm-probe" {
		if c.badNestedProbe {
			return VMExecResult{ExitCode: 1, Stderr: "private probe diagnostics"}, nil
		}
		return VMExecResult{Stdout: "nested_kvm_guest_execution_verified\n"}, nil
	}
	if len(argv) == 9 && argv[0] == systemctlGuest && argv[1] == "show" && (argv[8] == nativeScenarioUnit || argv[8] == nativeJoinedUnit) {
		if !c.scenarioStarted {
			return VMExecResult{Stdout: "LoadState=loaded\nActiveState=inactive\nSubState=dead\nResult=success\nExecMainCode=0\nExecMainStatus=0\n"}, nil
		}
		if c.badScenario {
			status := "1"
			if c.assertionLine != "" {
				status = "73"
				if argv[8] == nativeJoinedUnit {
					status = "94"
				}
			}
			return VMExecResult{Stdout: "LoadState=loaded\nActiveState=failed\nSubState=failed\nResult=exit-code\nExecMainCode=1\nExecMainStatus=" + status + "\n"}, nil
		}
		return VMExecResult{Stdout: "LoadState=loaded\nActiveState=active\nSubState=exited\nResult=success\nExecMainCode=1\nExecMainStatus=0\n"}, nil
	}
	if len(argv) == 2 && argv[0] == "/run/current-system/sw/bin/cat" && argv[1] == "/run/aginctus-testenv-native-assertion" {
		return VMExecResult{Stdout: c.assertionLine}, nil
	}
	if len(argv) == 4 && argv[0] == systemctlGuest && argv[1] == "start" && argv[2] == "--no-block" && (argv[3] == nativeScenarioUnit || argv[3] == nativeJoinedUnit) {
		c.scenarioStarted = true
		return VMExecResult{}, nil
	}
	if len(argv) != 2 || argv[0] != "/run/current-system/sw/bin/incus" || argv[1] != "--version" {
		return VMExecResult{}, errors.New("unexpected command")
	}
	return VMExecResult{Stdout: "synthetic-private-guest-version\n"}, nil
}

func (c *acceptanceFake) payloadPresent(context.Context, string) (bool, error) {
	return c.payloadBytes != nil, nil
}

func (c *acceptanceFake) writePayload(_ context.Context, _ string, data []byte) error {
	c.payloadBytes = append([]byte(nil), data...)
	return nil
}

func (c *acceptanceFake) readPayload(context.Context, string) ([]byte, error) {
	if c.badPayload {
		return []byte("corrupt"), nil
	}
	return append([]byte(nil), c.payloadBytes...), nil
}

func (c *acceptanceFake) Stop(ctx context.Context, name string) error {
	if name == "foreign-sentinel" {
		panic("foreign mutation")
	}
	if c.changeForeign {
		v := c.vms["foreign-sentinel"]
		v.Status = "Changed"
		c.vms[v.Name] = v
	}
	return c.fakeIncusVMClient.Stop(ctx, name)
}

func (c *acceptanceFake) RootVolumePresent(_ context.Context, pool, name string) (bool, error) {
	if pool != "testenv" || !strings.HasPrefix(name, "testenv-vm-") {
		panic("unscoped volume query")
	}
	c.volumeQueries++
	_, exists := c.vms[name]
	return (exists && !c.missingLiveVolume) || c.lingeringVolume, nil
}

func acceptanceFixture(t *testing.T) (*acceptanceFake, *IncusVMBackend, IncusAcceptanceOptions) {
	t.Helper()
	c := &acceptanceFake{fakeIncusVMClient: newFakeIncusClient(t)}
	c.vms["foreign-sentinel"] = IncusVMInstance{Name: "foreign-sentinel", Type: "virtual-machine", Status: "Stopped", Config: map[string]string{"user.note": "private-foreign-metadata"}}
	b, err := newTestIncusBackend(c, "testenv")
	if err != nil {
		t.Fatal(err)
	}
	cfg := IncusAcceptanceOptions{Acknowledgement: DisposableWorkerAcknowledgement, SocketPath: "/var/lib/incus/unix.socket",
		Project: DefaultVMProject, ImageFingerprint: c.image, PolicyKeyPath: "/run/credentials/key",
		ReportRoot: "/var/lib/worker/evidence", ForeignInstance: "foreign-sentinel", Revision: "test-source"}
	return c, b, cfg
}

func runAcceptanceFixture(t *testing.T, b *IncusVMBackend, cfg IncusAcceptanceOptions, save func(IncusAcceptanceReport) error,
	wait func(context.Context, time.Time) error) (IncusAcceptanceReport, error) {
	t.Helper()
	return runIncusAcceptance(context.Background(), b, cfg, newIncusAcceptanceReport(cfg, strings.Repeat("a", 24)), save, wait)
}

func checkStatus(r IncusAcceptanceReport, id string) string {
	for _, c := range r.Results {
		if c.ID == id {
			return c.Status
		}
	}
	return "missing"
}

func TestIncusAcceptanceUsesSignedBackendAndActualScopedExpiry(t *testing.T) {
	c, b, cfg := acceptanceFixture(t)
	saves, waited := 0, false
	r, err := runAcceptanceFixture(t, b, cfg, func(r IncusAcceptanceReport) error {
		saves++
		data, err := json.Marshal(r)
		if err != nil {
			return err
		}
		for _, secret := range []string{"synthetic-private", "private-foreign-metadata"} {
			if strings.Contains(string(data), secret) {
				t.Fatal("untrusted output persisted")
			}
		}
		for _, ref := range r.Handles {
			if b.verifyRef(ref) != nil {
				t.Fatal("unsigned handle persisted")
			}
		}
		return nil
	}, func(_ context.Context, expiry time.Time) error {
		waited = true
		if time.Until(expiry) < 2*time.Minute {
			t.Fatal("TTL shortened")
		}
		b.now = func() time.Time { return expiry }
		return nil
	})
	if err != nil || r.Status != "pass" || len(r.Handles) != 2 || saves < 5 || !waited {
		t.Fatalf("bad acceptance result: %+v %v", r, err)
	}
	for _, id := range []string{"ephemeral_lifecycle", "retained_lifecycle", "scoped_ttl_recovery", "instance_cleanup", "foreign_preserved", "root_volumes"} {
		if checkStatus(r, id) != "pass" {
			t.Fatalf("missing actual check %s: %+v", id, r)
		}
	}
	for _, id := range []string{"crash_reboot", "nested_kvm_guest_execution", "native_instance_scenario", "native_joined_lifecycle_scenario", "payload_transfer", "nested_isolation", "storage_reclamation", "report_retention"} {
		if checkStatus(r, id) != "not_verified" {
			t.Fatalf("overclaimed %s", id)
		}
	}
	if len(c.vms) != 1 || c.vms["foreign-sentinel"].Status != "Stopped" || c.volumeQueries != 4 || len(c.commands) != 4 {
		t.Fatal("incorrect resources/commands/inventory", c)
	}
	if got := strings.Join(c.calls, ","); got != "list,create,start,stop,create,start,stop,delete" {
		t.Fatal("alternate lifecycle or broad sweep", got)
	}
}

func TestIncusAcceptanceFailuresKeepEvidenceAndCleanOnlyOwnedRuns(t *testing.T) {
	for _, fault := range []string{"missing-volume", "lingering-volume", "bad-probe", "uncertain-create", "foreign-change", "save-failure", "early-expiry", "cancellation"} {
		t.Run(fault, func(t *testing.T) {
			c, b, cfg := acceptanceFixture(t)
			c.missingLiveVolume = fault == "missing-volume"
			c.lingeringVolume = fault == "lingering-volume"
			c.badProbe = fault == "bad-probe"
			c.createUncertain = fault == "uncertain-create"
			c.changeForeign = fault == "foreign-change"
			var recorded IncusAcceptanceReport
			r, err := runAcceptanceFixture(t, b, cfg, func(r IncusAcceptanceReport) error {
				recorded = r
				if fault == "save-failure" {
					return errors.New("synthetic-private-storage-error")
				}
				return nil
			}, func(_ context.Context, expiry time.Time) error {
				if fault == "cancellation" {
					return context.Canceled
				}
				if fault != "early-expiry" {
					b.now = func() time.Time { return expiry }
				}
				return nil
			})
			if err == nil || r.Status != "fail" || len(r.Handles) == 0 || len(recorded.Handles) == 0 {
				t.Fatalf("failure lost evidence: %+v %v", r, err)
			}
			if len(c.vms) != 1 || checkStatus(r, "instance_cleanup") != "pass" {
				t.Fatal("owned cleanup failed", c.vms)
			}
			if fault == "lingering-volume" || fault == "missing-volume" {
				if checkStatus(r, "root_volumes") == "pass" {
					t.Fatal("instance absence substituted for volume proof")
				}
			}
			if fault == "foreign-change" && checkStatus(r, "foreign_preserved") != "fail" {
				t.Fatal("foreign drift hidden")
			}
			if (fault == "early-expiry" || fault == "cancellation") && checkStatus(r, "scoped_ttl_recovery") != "not_verified" {
				t.Fatal("TTL proof fabricated")
			}
		})
	}
}

func TestIncusAcceptancePreflightNeverAdoptsExistingRuns(t *testing.T) {
	for _, fault := range []string{"owned-run", "loose-policy", "missing-foreign", "signed-foreign", "unavailable-inventory"} {
		t.Run(fault, func(t *testing.T) {
			c, b, cfg := acceptanceFixture(t)
			switch fault {
			case "owned-run":
				if _, err := b.Create(context.Background(), admittedSpec()); err != nil {
					t.Fatal(err)
				}
			case "loose-policy":
				delete(c.policy, "restricted.devices.nic")
			case "missing-foreign":
				delete(c.vms, cfg.ForeignInstance)
			case "signed-foreign":
				c.vms[cfg.ForeignInstance].Config[incusPolicyKey] = "foreign-policy"
			case "unavailable-inventory":
				b.client = c.fakeIncusVMClient
			}
			c.calls = nil
			_, err := runAcceptanceFixture(t, b, cfg, func(IncusAcceptanceReport) error { t.Fatal("unexpected evidence update"); return nil }, waitAcceptanceExpiry)
			if err == nil {
				t.Fatal("unsafe preflight accepted")
			}
			for _, call := range c.calls {
				if call != "list" {
					t.Fatal("preflight mutated worker", call)
				}
			}
		})
	}
}

func TestIncusAcceptanceRecoveryDoesNotSweepConcurrentSignedRuns(t *testing.T) {
	c, b, cfg := acceptanceFixture(t)
	var other VMRef
	r, err := runAcceptanceFixture(t, b, cfg, func(IncusAcceptanceReport) error { return nil }, func(ctx context.Context, expiry time.Time) error {
		var err error
		other, err = b.Create(ctx, admittedSpec())
		if err != nil {
			return err
		}
		b.now = func() time.Time { return expiry }
		return nil
	})
	if err != nil || r.Status != "pass" || len(c.vms) != 2 || c.vms[other.Instance].Status != "Running" {
		t.Fatalf("scoped recovery touched another run: %+v %v", r, err)
	}
}

func TestIncusAcceptanceRejectsUntrustedOperatorConfiguration(t *testing.T) {
	_, _, cfg := acceptanceFixture(t)
	if err := cfg.validate(); err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*IncusAcceptanceOptions){
		func(c *IncusAcceptanceOptions) { c.Acknowledgement = "yes" },
		func(c *IncusAcceptanceOptions) { c.SocketPath = "/tmp/pilot.socket" },
		func(c *IncusAcceptanceOptions) { c.Project = "default" },
		func(c *IncusAcceptanceOptions) { c.ImageFingerprint = "latest" },
		func(c *IncusAcceptanceOptions) { c.ForeignInstance = "testenv-vm-foreign" },
		func(c *IncusAcceptanceOptions) { c.PolicyKeyPath = "key" },
		func(c *IncusAcceptanceOptions) { c.ReportRoot = "/tmp/../evidence" },
	} {
		bad := cfg
		change(&bad)
		if _, err := RunTrustedIncusAcceptance(context.Background(), bad); err == nil {
			t.Fatal("invalid operator input reached daemon")
		}
	}
	path := filepath.Join(t.TempDir(), "marker")
	if err := os.Symlink("/dev/null", path); err != nil {
		t.Fatal(err)
	}
	if err := checkDisposableWorkerMarker(path); err == nil {
		t.Fatal("untrusted marker accepted")
	}
}

func TestIncusAcceptancePrivateEvidenceRetainsSignedHandlesAndBounds(t *testing.T) {
	_, b, cfg := acceptanceFixture(t)
	ref, err := b.Create(context.Background(), admittedSpec())
	if err != nil {
		t.Fatal(err)
	}
	r := newIncusAcceptanceReport(cfg, strings.Repeat("a", 24))
	r.Handles = append(r.Handles, ref)
	dir := t.TempDir()
	if err := saveIncusAcceptanceReport(dir, r); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "result.json")
	data, err := filestate.ReadPrivateFile(path, 32*1024)
	if err != nil {
		t.Fatal(err)
	}
	var stored IncusAcceptanceReport
	if err := json.Unmarshal(data, &stored); err != nil || len(stored.Handles) != 1 || b.verifyRef(stored.Handles[0]) != nil {
		t.Fatalf("lost authenticated recovery evidence: %v", err)
	}
	r.Revision = strings.Repeat("oversized", 5000)
	if err := saveIncusAcceptanceReport(dir, r); err == nil {
		t.Fatal("unbounded report persisted")
	}
	again, err := filestate.ReadPrivateFile(path, 32*1024)
	if err != nil || string(again) != string(data) {
		t.Fatal("failed replacement corrupted retained evidence")
	}
}

func TestIncusAcceptanceRequiresNestedKVMOnlyWhenSelected(t *testing.T) {
	for _, fail := range []bool{false, true} {
		c, b, cfg := acceptanceFixture(t)
		cfg.RequireNestedKVM = true
		c.badNestedProbe = fail
		r, err := runAcceptanceFixture(t, b, cfg, func(IncusAcceptanceReport) error { return nil }, func(_ context.Context, expiry time.Time) error {
			b.now = func() time.Time { return expiry }
			return nil
		})
		if fail {
			if err == nil || r.Status != "fail" || checkStatus(r, "nested_kvm_guest_execution") != "fail" {
				t.Fatalf("probe failure admitted: %+v %v", r, err)
			}
		} else if err != nil || checkStatus(r, "nested_kvm_guest_execution") != "pass" || len(c.commands) != 6 {
			t.Fatalf("probe not observed for both runs: %+v %v", r, err)
		}
		if checkStatus(r, "nested_isolation") != "not_verified" || len(c.vms) != 1 || checkStatus(r, "instance_cleanup") != "pass" {
			t.Fatalf("overclaimed isolation or failed cleanup: %+v", r)
		}
	}
}

func TestIncusAcceptanceRunsFixedNativeScenarioAndCleans(t *testing.T) {
	for _, fail := range []bool{false, true} {
		c, b, cfg := acceptanceFixture(t)
		cfg.Scenario = nativeInstanceScenario
		c.badScenario = fail
		r, err := runAcceptanceFixture(t, b, cfg, func(IncusAcceptanceReport) error { return nil }, func(_ context.Context, expiry time.Time) error {
			b.now = func() time.Time { return expiry }
			return nil
		})
		if !c.scenarioStarted || len(c.vms) != 1 || checkStatus(r, "instance_cleanup") != "pass" {
			t.Fatalf("scenario or cleanup missing: %+v %v", r, err)
		}
		if fail {
			if err == nil || checkStatus(r, "native_instance_scenario") != "fail" || r.Status != "fail" || r.FailureStage != "native_instance_scenario_unit_failed" || checkStatus(r, "root_volumes") != "pass" {
				t.Fatalf("failed scenario accepted: %+v %v", r, err)
			}
		} else if err != nil || checkStatus(r, "native_instance_scenario") != "pass" || r.Scenario != nativeInstanceScenario || r.Status != "pass" {
			t.Fatalf("scenario evidence missing: %+v %v", r, err)
		}
	}
}

func TestIncusAcceptanceRejectsOtherScenarios(t *testing.T) {
	_, _, cfg := acceptanceFixture(t)
	cfg.Scenario = "full-stack"
	if cfg.validate() == nil {
		t.Fatal("unreviewed scenario accepted")
	}
	cfg.Scenario = nativeInstanceScenario
	cfg.RequireNestedKVM = true
	if cfg.validate() == nil {
		t.Fatal("incompatible image gates accepted")
	}
}

func TestIncusAcceptanceRequiresSyntheticPayloadTransfer(t *testing.T) {
	for _, fail := range []bool{false, true} {
		c, b, cfg := acceptanceFixture(t)
		cfg.RequirePayloadTransfer = true
		c.badPayload = fail
		r, err := runAcceptanceFixture(t, b, cfg, func(IncusAcceptanceReport) error { return nil }, func(_ context.Context, expiry time.Time) error {
			b.now = func() time.Time { return expiry }
			return nil
		})
		if len(c.vms) != 1 || checkStatus(r, "instance_cleanup") != "pass" || checkStatus(r, "root_volumes") != "pass" {
			t.Fatalf("transfer cleanup unverified: %+v %v", r, err)
		}
		if fail {
			if err == nil || r.Status != "fail" || r.FailureStage != "payload_transfer" || checkStatus(r, "payload_transfer") != "fail" {
				t.Fatalf("corrupt transfer accepted: %+v %v", r, err)
			}
		} else if err != nil || r.Status != "pass" || checkStatus(r, "payload_transfer") != "pass" || string(c.payloadBytes) != syntheticGuestPayload {
			t.Fatalf("fixed payload not delivered: %+v %v", r, err)
		}
	}
}

func TestIncusAcceptanceReportsBoundedNativeAssertionAndCleans(t *testing.T) {
	for _, tc := range []struct{ line, want string }{
		{"134\n", "native_instance_scenario_assertion_line_134"},
		{"private-output\n", "native_instance_scenario_step_9"},
	} {
		c, b, cfg := acceptanceFixture(t)
		cfg.Scenario = nativeInstanceScenario
		c.badScenario = true
		c.assertionLine = tc.line
		r, err := runAcceptanceFixture(t, b, cfg, func(IncusAcceptanceReport) error { return nil }, waitAcceptanceExpiry)
		if err == nil || r.FailureStage != tc.want || checkStatus(r, "native_instance_scenario") != "fail" ||
			checkStatus(r, "instance_cleanup") != "pass" || len(c.vms) != 1 {
			t.Fatalf("failed scenario lost diagnostic or cleanup: %+v %v", r, err)
		}
	}
}

func TestIncusAcceptanceJoinedScenarioAndCleanup(t *testing.T) {
	for _, fail := range []bool{false, true} {
		c, b, cfg := acceptanceFixture(t)
		cfg.Scenario = nativeJoinedScenario
		c.badScenario = fail
		r, err := runAcceptanceFixture(t, b, cfg, func(IncusAcceptanceReport) error { return nil }, func(_ context.Context, expiry time.Time) error {
			b.now = func() time.Time { return expiry }
			return nil
		})
		want := "pass"
		if fail {
			want = "fail"
		}
		if (err != nil) != fail || r.Status != want || checkStatus(r, "native_joined_lifecycle_scenario") != want ||
			checkStatus(r, "native_instance_scenario") != "not_verified" || checkStatus(r, "instance_cleanup") != "pass" ||
			checkStatus(r, "root_volumes") != "pass" || len(c.vms) != 1 {
			t.Fatalf("joined scenario or cleanup: %+v %v", r, err)
		}
		starts := 0
		for _, argv := range c.commands {
			if len(argv) == 4 && argv[0] == systemctlGuest && argv[1] == "start" {
				if argv[3] != nativeJoinedUnit {
					t.Fatalf("wrong unit: %v", argv)
				}
				starts++
			}
		}
		if starts != 1 {
			t.Fatalf("expected one fixed unit launch, got %d", starts)
		}
		if fail && r.FailureStage != "native_joined_lifecycle_scenario_unit_failed" {
			t.Fatalf("wrong failure stage: %s", r.FailureStage)
		}
	}
}

func TestIncusAcceptanceJoinedAssertionLine(t *testing.T) {
	c, b, cfg := acceptanceFixture(t)
	cfg.Scenario = nativeJoinedScenario
	c.badScenario = true
	c.assertionLine = "134\n"
	r, err := runAcceptanceFixture(t, b, cfg, func(IncusAcceptanceReport) error { return nil }, waitAcceptanceExpiry)
	if err == nil || r.FailureStage != "native_joined_lifecycle_scenario_assertion_line_134" ||
		checkStatus(r, "instance_cleanup") != "pass" || len(c.vms) != 1 {
		t.Fatalf("joined failure lost diagnostic or cleanup: %+v %v", r, err)
	}
}
