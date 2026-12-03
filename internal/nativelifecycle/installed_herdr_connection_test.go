package nativelifecycle

import "testing"

func TestConnectionActionDoesNotJournalReads(t *testing.T) {
	for _, tc := range []struct{command []string; want string}{
		{[]string{"aginctus-ssh-authorize","inspect","agent"},""},
		{[]string{"aginctus-ssh-authorize","reconcile","agent"},"ssh-authorize"},
		{[]string{"aginctus-ssh-host-trust","reconcile","aginctus-agent"},"ssh-pin"},
		{[]string{"aginctus-ssh-machine-config","reconcile","aginctus-agent","10.0.0.2","1"},"ssh-configure"},
		{[]string{"herdr","machine","add","aginctus-agent"},"herdr-register"},
		{[]string{"herdr","machine","list","--json"},""},
	} {
		if got:=connectionAction(tc.command);got!=tc.want{t.Fatalf("unexpected action %q",got)}
	}
}
