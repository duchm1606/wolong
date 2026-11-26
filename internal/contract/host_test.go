package contract

import (
	"reflect"
	"testing"
)

func TestStopStateIsClosedAndNeverKilled(t *testing.T) {
	for _, s := range []StopState{StopRequested, StopHostConfirmed, StopLeaseRevoked} {
		if !s.Valid() {
			t.Fatalf("%q must be valid", s)
		}
	}
	for _, s := range []StopState{"", "killed", "stopped", "dead"} {
		if s.Valid() {
			t.Fatalf("%q must not be a stop state", s)
		}
	}
	if StopRequested.LeaseEnded() || !StopHostConfirmed.LeaseEnded() || !StopLeaseRevoked.LeaseEnded() {
		t.Fatal("only a confirmed stop or a revoked lease ends the lease")
	}
}

func TestEffectiveHostStatusPrecedence(t *testing.T) {
	cases := []struct {
		stored   string
		draining bool
		want     HostStatus
	}{
		{"online", false, HostOnline}, {"online", true, HostDraining}, {"partitioned", true, HostPartitioned}, {"dead", true, HostDead}, {"dead", false, HostDead},
	}
	for _, c := range cases {
		if got := EffectiveHostStatus(c.stored, c.draining); got != c.want || !got.Valid() {
			t.Fatalf("%v: got %q want %q", c, got, c.want)
		}
	}
}

func TestCommandSetsAreClosed(t *testing.T) {
	for _, c := range []TaskCommand{CmdPause, CmdResume, CmdStop, CmdArchive, CmdUnarchive, CmdReopen} {
		if !c.Valid() {
			t.Fatal(c)
		}
	}
	for _, c := range []HostCommand{HostCmdDrain, HostCmdUndrain, HostCmdDeclareDead} {
		if !c.Valid() {
			t.Fatal(c)
		}
	}
	if TaskCommand("kill").Valid() || HostCommand("kill").Valid() || TaskCommand("").Valid() {
		t.Fatal("unknown commands must be invalid")
	}
}

func TestAllowedTaskCommandsStateMachine(t *testing.T) {
	cs := func(c ...TaskCommand) []TaskCommand { return c }
	cases := []struct {
		name string
		f    TaskFacts
		want []TaskCommand
	}{
		{"active write", TaskFacts{Status: "active", LifecycleTier: "ACTIVE", HomeHostID: "h"}, cs(CmdPause, CmdStop)},
		{"active read-only has nothing to stop", TaskFacts{Status: "active", LifecycleTier: "ACTIVE"}, cs(CmdPause)},
		{"queued", TaskFacts{Status: "parked_waiting", Queued: true}, cs(CmdPause)},
		{"paused", TaskFacts{Status: "parked_waiting", HomeHostID: "h"}, cs(CmdResume, CmdArchive, CmdStop)},
		{"decision parked", TaskFacts{Status: "parked_needs_decision", HomeHostID: "h"}, cs(CmdArchive, CmdStop)},
		{"stop requested: nothing, whatever the status", TaskFacts{Status: "active", StopState: StopRequested, HomeHostID: "h"}, nil},
		{"frozen: only stop", TaskFacts{Status: "frozen_partition", HomeHostID: "h"}, cs(CmdStop)},
		{"frozen with an archive request: stop or undo", TaskFacts{Status: "frozen_partition", HomeHostID: "h", ArchiveGrace: true}, cs(CmdStop, CmdUnarchive)},
		{"stop confirmed: reassign or archive", TaskFacts{Status: "parked_waiting", StopState: StopHostConfirmed, HomeHostID: "h"}, cs(CmdResume, CmdArchive)},
		{"lease revoked: reassign or archive", TaskFacts{Status: "parked_needs_decision", StopState: StopLeaseRevoked, HomeHostID: "h"}, cs(CmdResume, CmdArchive)},
		{"archive grace: only undo", TaskFacts{Status: "parked_needs_decision", ArchiveGrace: true, HomeHostID: "h"}, cs(CmdUnarchive)},
		{"archiving right now: nothing", TaskFacts{Status: "parked_needs_decision", ArchiveClaimed: true}, nil},
		{"archived", TaskFacts{Status: "parked_waiting", LifecycleTier: "ARCHIVED"}, cs(CmdUnarchive, CmdReopen)},
		{"purged: terminal", TaskFacts{Status: "parked_waiting", LifecycleTier: "PURGED"}, nil},
		{"done", TaskFacts{Status: "done"}, cs(CmdArchive, CmdReopen)},
	}
	for _, c := range cases {
		if got := AllowedTaskCommands(c.f); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: got %v want %v", c.name, got, c.want)
		}
	}
}
