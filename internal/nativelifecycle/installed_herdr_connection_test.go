package nativelifecycle

import (
	"testing"
	"time"

	"github.com/lxc/incus/v7/shared/api"
)

func TestVerifyConnectionGuestChecksActualDeviceMaps(t *testing.T) {
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	devices := map[string]map[string]string{"root": {"type": "disk", "path": "/", "pool": "pool"}}
	instance := &api.Instance{}
	instance.Project = "team"
	instance.Name = "aginctus-dev"
	instance.Type = "container"
	instance.Status = "Running"
	instance.CreatedAt = at
	instance.Config = map[string]string{"volatile.base_image": "fingerprint", "user.aginctus.managed": "true"}
	instance.ExpandedConfig = instance.Config
	instance.Devices = map[string]map[string]string{"root": {"type": "disk", "path": "/", "pool": "pool"}}
	instance.ExpandedDevices = instance.Devices
	markers := map[string]string{"user.aginctus.managed": "true"}
	if !verifyConnectionGuest(instance, "team", "aginctus-dev", "fingerprint", at, markers, devices) {
		t.Fatal("valid Incus device maps rejected")
	}
	instance.ExpandedDevices = map[string]map[string]string{"root": {"type": "disk", "path": "/", "pool": "foreign"}}
	if verifyConnectionGuest(instance, "team", "aginctus-dev", "fingerprint", at, markers, devices) {
		t.Fatal("unexpected expanded device accepted")
	}
}

func TestConnectionActionDoesNotJournalReads(t *testing.T) {
	for _, tc := range []struct {
		command []string
		want    string
	}{
		{[]string{"aginctus-ssh-authorize", "inspect", "agent"}, ""},
		{[]string{"aginctus-ssh-authorize", "reconcile", "agent"}, "ssh-authorize"},
		{[]string{"aginctus-ssh-host-trust", "reconcile", "aginctus-agent"}, "ssh-pin"},
		{[]string{"aginctus-ssh-machine-config", "reconcile", "aginctus-agent", "10.0.0.2", "1"}, "ssh-configure"},
		{[]string{"herdr", "machine", "add", "aginctus-agent"}, "herdr-register"},
		{[]string{"herdr", "machine", "list", "--json"}, ""},
	} {
		if got := connectionAction(tc.command); got != tc.want {
			t.Fatalf("unexpected action %q", got)
		}
	}
}
