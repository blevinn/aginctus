package testenv

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"
)

const (
	nativeInstanceScenario = "native-instance"
	nativeJoinedScenario   = "native-joined-lifecycle"
	nativeJoinedUnit       = "aginctus-testenv-native-joined-lifecycle.service"
	nativeScenarioUnit     = "aginctus-testenv-native-instance.service"
	nativeScenarioTTL      = 35 * time.Minute
	nativeScenarioTimeout  = 30 * time.Minute
	systemctlGuest         = "/run/current-system/sw/bin/systemctl"
)

// Only reviewed image-time services and their corresponding evidence gates.
func nativeScenarioBinding(name string) (unit, gate string, ok bool) {
	switch name {
	case nativeInstanceScenario:
		return nativeScenarioUnit, "native_instance_scenario", true
	case nativeJoinedScenario:
		return nativeJoinedUnit, "native_joined_lifecycle_scenario", true
	default:
		return "", "", false
	}
}

// Fixed diagnostic stages are observations, not authority or proof of success.
type nativeScenarioFailure string

func (e nativeScenarioFailure) Error() string { return string(e) }

func nativeScenarioFailureStage(gate string, err error) string {
	var failure nativeScenarioFailure
	if errors.As(err, &failure) {
		return gate + "_" + string(failure)
	}
	return gate
}

// The pinned direct-guest adapter encodes its last fixture operation in
// exit statuses 64..127. No guest text enters the public diagnostic.
func nativeScenarioTerminalFailure(s nativeScenarioState) error {
	if s.code == "1" {
		status, err := strconv.Atoi(s.status)
		if err == nil && status >= 64 && status <= 127 {
			return nativeScenarioFailure("step_" + strconv.Itoa(status-64))
		}
	}
	return nativeScenarioFailure("unit_failed")
}

type nativeScenarioState struct {
	load, active, sub, result, code, status string
}

// Parse a bounded fixed systemctl show response, not a guest-authored
// arbitrary success marker. The image and its fixture must be independently
// reviewed and pinned; guest root can still forge guest-side observations.
func parseNativeScenarioState(output string) (nativeScenarioState, error) {
	var s nativeScenarioState
	fields := map[string]*string{
		"LoadState": &s.load, "ActiveState": &s.active, "SubState": &s.sub,
		"Result": &s.result, "ExecMainCode": &s.code, "ExecMainStatus": &s.status,
	}
	for _, line := range strings.Split(strings.TrimSuffix(output, "\n"), "\n") {
		key, value, ok := strings.Cut(line, "=")
		dest, known := fields[key]
		if !ok || !known || value == "" || *dest != "" {
			return nativeScenarioState{}, errors.New("invalid native scenario state response")
		}
		*dest = value
	}
	for _, dest := range fields {
		if *dest == "" {
			return nativeScenarioState{}, errors.New("incomplete native scenario state response")
		}
	}
	if s.load != "loaded" {
		return nativeScenarioState{}, errors.New("native scenario unit unavailable")
	}
	return s, nil
}

func readNativeScenarioState(ctx context.Context, b VMBackend, ref VMRef, unit string) (nativeScenarioState, error) {
	out, err := b.Exec(ctx, ref, []string{systemctlGuest, "show",
		"--property=LoadState", "--property=ActiveState", "--property=SubState",
		"--property=Result", "--property=ExecMainCode", "--property=ExecMainStatus",
		unit}, 10*time.Second)
	if err != nil {
		return nativeScenarioState{}, nativeScenarioFailure("transport")
	}
	if out.ExitCode != 0 || out.Stderr != "" {
		return nativeScenarioState{}, nativeScenarioFailure("command")
	}
	state, err := parseNativeScenarioState(out.Stdout)
	if err != nil {
		return nativeScenarioState{}, nativeScenarioFailure("parse")
	}
	return state, nil
}

func readNativeAssertionLine(ctx context.Context, b VMBackend, ref VMRef) (int, bool) {
	out, err := b.Exec(ctx, ref, []string{"/run/current-system/sw/bin/cat", "/run/aginctus-testenv-native-assertion"}, 5*time.Second)
	if err != nil || out.ExitCode != 0 || out.Stderr != "" {
		return 0, false
	}
	return parseNativeAssertionLine(out.Stdout)
}

func parseNativeAssertionLine(output string) (int, bool) {
	line, err := strconv.Atoi(strings.TrimSuffix(output, "\n"))
	return line, err == nil && line >= 1 && line <= 9999 && output == strconv.Itoa(line)+"\n"
}

// runNativeScenario uses only the signed guest execution capability.
// Launch once and poll bounded guest unit state; never retry an uncertain
// launch or widen the per-exec deadline. VM destruction is the caller's
// independent cleanup path even after a cancelled or failed poll.
func runNativeScenario(ctx context.Context, b VMBackend, ref VMRef, scenario string) error {
	unit, _, ok := nativeScenarioBinding(scenario)
	if !ok {
		return errors.New("unreviewed native scenario")
	}
	ctx, cancel := context.WithTimeout(ctx, nativeScenarioTimeout)
	defer cancel()
	initial, err := readNativeScenarioState(ctx, b, ref, unit)
	if err != nil {
		return nativeScenarioFailure("initial_" + err.Error())
	}
	if initial.active != "inactive" || initial.sub != "dead" ||
		initial.result != "success" || initial.code != "0" || initial.status != "0" {
		return nativeScenarioFailure("initial_state")
	}
	out, err := b.Exec(ctx, ref, []string{systemctlGuest, "start", "--no-block", unit}, 10*time.Second)
	if err != nil {
		return nativeScenarioFailure("launch_transport")
	}
	if out.ExitCode != 0 || out.Stdout != "" || out.Stderr != "" {
		return nativeScenarioFailure("launch_command")
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		state, err := readNativeScenarioState(ctx, b, ref, unit)
		if err != nil {
			return nativeScenarioFailure("poll_" + err.Error())
		}
		if state.active == "active" && state.sub == "exited" &&
			state.result == "success" && state.code == "1" && state.status == "0" {
			return ctx.Err()
		}
		if state.result != "success" || (state.active != "activating" && state.active != "inactive") {
			failure := nativeScenarioTerminalFailure(state)
			if (scenario == nativeInstanceScenario && failure == nativeScenarioFailure("step_9")) ||
				(scenario == nativeJoinedScenario && failure == nativeScenarioFailure("step_30")) {
				// Best effort, while the same signed guest is still alive.
				// No arbitrary output or change to cleanup/acceptance authority.
				if line, ok := readNativeAssertionLine(ctx, b, ref); ok {
					return nativeScenarioFailure("assertion_line_" + strconv.Itoa(line))
				}
			}
			return failure
		}
		timer := time.NewTimer(time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}
