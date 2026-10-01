package device

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"agentmate/internal/adapter"
	"agentmate/internal/codexusage"
	"agentmate/internal/model"
)

type projected struct {
	key, identity, payload string
	revision               uint64
	session                model.Session
}

var priorities = map[string]int{
	model.StatePermissionRequired: 0,
	model.StateWaitingForInput:    1,
	model.StateThinking:           2,
	model.StateWorking:            3,
	model.StateStale:              4,
	model.StateTaskFailed:         5,
	model.StateTaskCanceled:       6,
	model.StateTaskSuccess:        7,
	model.StateReady:              8,
	model.StateInitializing:       9,
	model.StateOffline:            10,
}

func selected(status model.Status, max int) []model.Session {
	var sessions []model.Session
	for _, s := range status.Sessions {
		_, ok := adapter.Get(s.Provider)
		if s.State != model.StateEnded && ok {
			sessions = append(sessions, s)
		}
	}
	sort.Slice(sessions, func(i, j int) bool {
		a, b := sessions[i], sessions[j]
		if priorities[a.State] != priorities[b.State] {
			return priorities[a.State] < priorities[b.State]
		}
		return a.Provider+":"+a.SessionID < b.Provider+":"+b.SessionID
	})
	if len(sessions) > max {
		sessions = sessions[:max]
	}
	return sessions
}
func bp(value float64) int {
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return 0
	}
	return int(math.Round(math.Max(0, math.Min(100, value)) * 100))
}
func sessionPayload(s model.Session) string {
	return sessionPayloadForDevice(s, true)
}

func sessionPayloadForDevice(s model.Session, taskStates bool) string {
	a, _ := adapter.Get(s.Provider)
	deviceProvider := s.Provider
	if a != nil {
		deviceProvider = a.Name()
	}
	task := "-"
	finished := "0"
	if s.LastTask != nil {
		task = s.LastTask.Status
		finished = strconv.FormatInt(s.LastTask.FinishedAt.Unix(), 10)
	}
	ctx := ",,,"
	if a != nil && a.IsContextSupported() {
		ctx = "?,?,?,?"
		if u := s.ContextUsage; u != nil && u.WindowTokens > 0 && u.UsedTokens >= 0 && u.UsedTokens <= u.WindowTokens && u.UsedPercent >= 0 && u.UsedPercent <= 100 {
			ctx = fmt.Sprintf("%d,%d,%d,%d", u.UsedTokens, u.WindowTokens, bp(u.UsedPercent), u.UpdatedAt.Unix())
		}
	}
	state := s.State
	if !taskStates && state == model.StateThinking {
		state = model.StateWorking
	}
	if !taskStates && (state == model.StateTaskSuccess || state == model.StateTaskCanceled || state == model.StateTaskFailed) {
		state = model.StateReady
	}
	return fmt.Sprintf("%s,%s,%s,%s,%s,%s", deviceProvider, state, task, finished, strconv.FormatUint(uint64(s.TaskSeconds), 10), ctx)
}
func taskSeconds(s model.Session, now time.Time) uint32 {
	seconds := uint64(s.TaskSeconds)
	if !s.TaskRunningAt.IsZero() && now.After(s.TaskRunningAt) {
		seconds += uint64(now.Sub(s.TaskRunningAt) / time.Second)
	}
	if seconds > math.MaxUint32 {
		return math.MaxUint32
	}
	return uint32(seconds)
}
func sessionCommand(epoch string, p projected, now time.Time) string {
	f := strings.SplitN(p.payload, ",", 5)
	// The fifth field is the stored duration followed by the context fields.
	remainder := strings.SplitN(f[4], ",", 2)
	return fmt.Sprintf("AT+SESSION=%s,%s,%d,%s,%s,%s,%s,%d,%s", epoch, p.key, p.revision, f[0], f[1], f[2], f[3], taskSeconds(p.session, now), remainder[1])
}

func usageCommands(epoch string, s codexusage.Snapshot, max int) []string {
	if !s.Available || max <= 0 {
		return nil
	}
	limits := append([]codexusage.Limit(nil), s.Limits...)
	sort.Slice(limits, func(i, j int) bool { return limits[i].ID < limits[j].ID })
	var commands []string
	for i, l := range limits {
		metric := "l" + strconv.FormatInt(int64(i+1), 36)
		if len(metric) > 8 {
			break
		}
		for _, w := range []struct {
			name  string
			value *codexusage.Window
		}{{"primary", l.Primary}, {"second", l.Secondary}} {
			if w.value == nil {
				continue
			}
			used := "-"
			reset, duration := int64(0), 0
			if w.value.UsedPercent != nil {
				used = strconv.Itoa(bp(*w.value.UsedPercent))
			}
			if w.value.ResetsAt != nil {
				reset = *w.value.ResetsAt
			}
			if w.value.WindowDurationMins != nil && *w.value.WindowDurationMins > 0 {
				duration = *w.value.WindowDurationMins * 60
			}
			if used == "-" {
				reset, duration = 0, 0
			}
			commands = append(commands, fmt.Sprintf("AT+USAGE=%s,codex,%s,%s,%s,%d,%d,%d", epoch, metric, w.name, used, reset, duration, s.UpdatedAt.Unix()))
			if len(commands) == max {
				return commands
			}
		}
	}
	return commands
}
