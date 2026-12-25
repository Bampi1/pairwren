package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"time"
)

// Limit is how much of an account's 5-hour limit is used.
type Limit struct {
	Percent float64 `json:"percent"`
	Resets  int64   `json:"resets,omitempty"` // seconds since 1970
}

// readLimit asks a tool for the limit. This sends no prompt, so it uses nothing.
// It returns nil when the tool does not say, as with an API key.
func readLimit(ctx context.Context, agent string) *Limit {
	path, err := findAgent(agent)
	if err != nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	var l *Limit
	if agent == Claude {
		exchangeEnv(ctx, path, []string{"-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose", "--strict-mcp-config"}, leanEnv(), []string{
			`{"type":"control_request","request_id":"1","request":{"subtype":"initialize"}}`,
			`{"type":"control_request","request_id":"2","request":{"subtype":"get_usage","skip_behaviors":true}}`,
		}, func(line []byte) (done bool) { l, done = claudeLimit(line); return done })
		return l
	}
	exchange(ctx, path, []string{"app-server"}, []string{
		`{"id":1,"method":"initialize","params":{"clientInfo":{"name":"pairwren","title":"Pairwren","version":"` + version + `"}}}`,
		`{"method":"initialized"}`,
		`{"id":2,"method":"account/rateLimits/read"}`,
	}, func(line []byte) (done bool) { l, done = codexLimit(line); return done })
	return l
}

func claudeLimit(line []byte) (*Limit, bool) {
	var m struct {
		Type     string `json:"type"`
		Response struct {
			ID       string `json:"request_id"`
			Response struct {
				Limits struct {
					FiveHour *struct {
						Used    *float64 `json:"utilization"`
						Precise *float64 `json:"utilization_precise"`
						Resets  string   `json:"resets_at"`
					} `json:"five_hour"`
				} `json:"rate_limits"`
			} `json:"response"`
		} `json:"response"`
	}
	if json.Unmarshal(line, &m) != nil || m.Type != "control_response" || m.Response.ID != "2" {
		return nil, false
	}
	w := m.Response.Response.Limits.FiveHour
	if w == nil || w.Used == nil {
		return nil, true
	}
	l := &Limit{Percent: *w.Used}
	if w.Precise != nil {
		l.Percent = *w.Precise
	}
	if t, err := time.Parse(time.RFC3339, w.Resets); err == nil {
		l.Resets = t.Unix()
	}
	return l, true
}

func codexLimit(line []byte) (*Limit, bool) {
	var m struct {
		ID     int             `json:"id"`
		Method string          `json:"method"`
		Result json.RawMessage `json:"result"`
	}
	if json.Unmarshal(line, &m) != nil || m.Method != "" || m.ID != 2 {
		return nil, false
	}
	return codexLimitFrom(m.Result), true
}

func codexLimitFrom(result json.RawMessage) *Limit {
	type window struct {
		Used    float64 `json:"usedPercent"`
		Minutes int     `json:"windowDurationMins"`
		Resets  int64   `json:"resetsAt"`
	}
	var r struct {
		Limits struct {
			Primary   *window `json:"primary"`
			Secondary *window `json:"secondary"`
		} `json:"rateLimits"`
	}
	json.Unmarshal(result, &r)
	for _, w := range []*window{r.Limits.Primary, r.Limits.Secondary} {
		if w != nil && w.Minutes == 300 {
			return &Limit{Percent: w.Used, Resets: w.Resets}
		}
	}
	return nil
}

// meter follows what one run uses of each account's 5-hour limit.
type meter struct {
	last     map[string]*Limit
	readings map[string]int // taken between steps, so that they cover whole steps
	used     map[string]float64
	asked    map[string]float64 // what was used when the user last said to go on
}

func newMeter() *meter {
	return &meter{last: map[string]*Limit{}, readings: map[string]int{}, used: map[string]float64{}, asked: map[string]float64{}}
}

func (m *meter) add(agent string, l Limit) {
	if was := m.last[agent]; was != nil {
		switch {
		case l.Percent >= was.Percent:
			m.used[agent] += l.Percent - was.Percent
		case l.Resets > was.Resets+60: // a new 5 hours began
			m.used[agent] += l.Percent
		case was.Percent-l.Percent < 5:
			l.Percent = was.Percent // the two sources round differently
		}
	}
	m.last[agent] = &l
}

// over reports whether the user should be asked before more is used.
func (m *meter) over(agent string, pause int) bool {
	return pause > 0 && m.used[agent]-m.asked[agent] >= float64(pause)
}

func (m *meter) summary() string {
	out := ""
	for _, a := range []string{Claude, Codex} {
		if m.readings[a] < 2 {
			continue
		}
		if out != "" {
			out += " and "
		}
		part := "less than 1%"
		if m.used[a] >= 1 {
			part = fmt.Sprintf("about %d%%", int(math.Round(m.used[a])))
		}
		out += part + " of " + displayName(a) + "'s"
	}
	if out == "" {
		return ""
	}
	return "Used " + out + " 5-hour limit."
}
