package monitor

import (
	"time"
)

var (
	singboxTriggers = []string{"service.singbox", "port.udp443"}
	caddyTriggers   = []string{"service.caddy", "port.tcp443", "port.tcp80"}
	realityTriggers = []string{"service.reality", "port.reality"}
	hy2Triggers     = []string{"service.hy2", "port.hy2"}
)

// ServiceTriggers returns the health check IDs that must pass for svc to count
// as recovered. Callers outside the monitor loop (the restore transaction, for
// one) reuse them so there is a single definition of "this service is back".
func ServiceTriggers(svc string) []string {
	switch svc {
	case "sing-box":
		return append([]string(nil), singboxTriggers...)
	case "caddy":
		return append([]string(nil), caddyTriggers...)
	case "proxyctl-reality":
		return append([]string(nil), realityTriggers...)
	case "proxyctl-hy2":
		return append([]string(nil), hy2Triggers...)
	default:
		return nil
	}
}

func Decide(state State, checks map[string]string, now time.Time, paused bool) (State, map[string]string) {
	return DecideForServices(state, []string{"sing-box", "caddy"}, checks, now, paused)
}

func DecideForServices(state State, services []string, checks map[string]string, now time.Time, paused bool) (State, map[string]string) {
	actions := make(map[string]string)
	if state.Services == nil {
		state.Services = make(map[string]*ServiceState)
	}

	processService := func(svc string, triggers []string) {
		if state.Services[svc] == nil {
			state.Services[svc] = &ServiceState{}
		}
		svcState := state.Services[svc]

		hasFail := false
		allPass := true

		for _, t := range triggers {
			res, ok := checks[t]
			if !ok {
				allPass = false
				continue
			}
			if res == "fail" {
				hasFail = true
				allPass = false
				break
			} else if res != "pass" {
				allPass = false
			}
		}

		timeRewound := !svcState.LastCheckAt.IsZero() && now.Before(svcState.LastCheckAt)
		if !timeRewound {
			svcState.LastCheckAt = now
		}

		cooldownActive := now.Before(svcState.CooldownUntil)

		if hasFail {
			svcState.LastCheckResult = "fail"
			if !paused && !timeRewound {
				if svcState.FailureCount < 3 {
					svcState.FailureCount++
				}

				if svcState.FailureCount >= 3 && !cooldownActive {
					// A crash marker is a pending, already committed attempt. It must
					// be settled by observation before another restart is eligible.
					if !svcState.RecoveryInProgress {
						actions[svc] = "recover"
					} else {
						svcState.LastRecoveryResult = "incomplete"
						svcState.RecoveryInProgress = false
					}
				}
			}
		} else if allPass {
			svcState.LastCheckResult = "pass"
			if svcState.RecoveryInProgress {
				svcState.LastRecoveryResult = "incomplete"
				svcState.RecoveryInProgress = false
			}
			if !paused && !timeRewound {
				svcState.FailureCount = 0
			}
		} else {
			svcState.LastCheckResult = "warn_or_missing"
		}
	}

	for _, svc := range services {
		triggers := ServiceTriggers(svc)
		if len(triggers) == 0 {
			continue
		}
		processService(svc, triggers)
	}

	return state, actions
}
