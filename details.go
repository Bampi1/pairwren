package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"
)

// Model is one entry in a model menu. An empty ID means the tool's own default.
type Model struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Older       bool   `json:"older,omitempty"`

	// The effort levels this model has, lowest first, and the one it uses if the
	// user does not choose. Claude Code does not report the second.
	Efforts       []string `json:"efforts,omitempty"`
	DefaultEffort string   `json:"defaultEffort,omitempty"`
}

// Details is what a signed-in tool reports about the account. The models come
// from the tool, so they are the ones this account's plan can use.
type Details struct {
	Plan   string  `json:"plan"`
	Models []Model `json:"models"`
	Limit  *Limit  `json:"limit,omitempty"`
}

func knownEfforts(reported []string) []string {
	var out []string
	for _, e := range efforts {
		if slices.Contains(reported, e) {
			out = append(out, e)
		}
	}
	return out
}

func agentDetails(ctx context.Context, agent, path string) (Details, error) {
	if agent == Codex {
		return codexDetails(ctx, path)
	}
	return claudeDetails(ctx, path)
}

// exchange starts a tool, sends it some lines, and reads JSON lines until each
// returns true. No prompt is sent, so this uses none of the account's usage.
func exchange(ctx context.Context, path string, args, send []string, each func([]byte) bool) error {
	return exchangeEnv(ctx, path, args, nil, send, each)
}

func exchangeEnv(ctx context.Context, path string, args, env, send []string, each func([]byte) bool) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Dir = os.TempDir() // away from any project's own settings
	cmd.Env = env          // nil means unchanged
	prepare(cmd)
	cmd.Cancel = func() error { return killTree(cmd) }
	cmd.WaitDelay = 2 * time.Second
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	defer func() {
		stdin.Close()
		cancel()
		cmd.Wait()
	}()
	if _, err := io.WriteString(stdin, strings.Join(send, "\n")+"\n"); err != nil {
		return err
	}
	br := bufio.NewReader(stdout)
	for {
		line, err := br.ReadBytes('\n')
		if len(line) > 0 && line[0] == '{' && each(line) {
			return nil
		}
		if err != nil {
			return errors.New("the tool did not report its models")
		}
	}
}

func claudeDetails(ctx context.Context, path string) (Details, error) {
	var d Details
	err := exchange(ctx, path,
		[]string{"-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose", "--strict-mcp-config"},
		[]string{`{"type":"control_request","request_id":"1","request":{"subtype":"initialize"}}`},
		func(line []byte) bool { return parseClaudeDetails(line, &d) })
	return d, err
}

func parseClaudeDetails(line []byte, d *Details) bool {
	var m struct {
		Type     string `json:"type"`
		Response struct {
			Response struct {
				Models []struct {
					Value       string   `json:"value"`
					DisplayName string   `json:"displayName"`
					Description string   `json:"description"`
					Overflow    bool     `json:"overflow"`
					Efforts     []string `json:"supportedEffortLevels"`
				} `json:"models"`
				Account struct {
					Subscription string `json:"subscriptionType"`
				} `json:"account"`
			} `json:"response"`
		} `json:"response"`
	}
	if json.Unmarshal(line, &m) != nil || m.Type != "control_response" {
		return false
	}
	r := m.Response.Response
	d.Plan = claudePlan(r.Account.Subscription)
	for _, x := range r.Models {
		if x.Value == "default" {
			d.Models = append([]Model{{Name: "Default", Description: x.Description, Efforts: knownEfforts(x.Efforts)}}, d.Models...)
		} else if modelName.MatchString(x.Value) {
			d.Models = append(d.Models, Model{ID: x.Value, Name: x.DisplayName, Description: x.Description, Older: x.Overflow, Efforts: knownEfforts(x.Efforts)})
		}
	}
	return true
}

func claudePlan(s string) string {
	s = strings.TrimSpace(strings.TrimPrefix(s, "Claude "))
	if s == "" {
		return ""
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

func codexDetails(ctx context.Context, path string) (Details, error) {
	var c codexReplies
	err := exchange(ctx, path, []string{"app-server"}, []string{
		`{"id":1,"method":"initialize","params":{"clientInfo":{"name":"pairwren","title":"Pairwren","version":"` + version + `"}}}`,
		`{"method":"initialized"}`,
		`{"id":2,"method":"account/read","params":{}}`,
		`{"id":3,"method":"model/list","params":{"limit":100}}`,
		`{"id":4,"method":"config/read","params":{}}`,
	}, c.add)
	if err != nil {
		return Details{}, err
	}
	return c.details(), nil
}

type codexReplies struct {
	seen    int
	account struct {
		Type string `json:"type"`
		Plan string `json:"planType"`
	}
	models []struct {
		Model       string `json:"model"`
		DisplayName string `json:"displayName"`
		Description string `json:"description"`
		Hidden      bool   `json:"hidden"`
		IsDefault   bool   `json:"isDefault"`
		Effort      string `json:"defaultReasoningEffort"`
		Efforts     []struct {
			Level string `json:"reasoningEffort"`
		} `json:"supportedReasoningEfforts"`
	}
	configured struct {
		Model  string `json:"model"`
		Effort string `json:"model_reasoning_effort"`
	}
}

// add takes one line and reports whether all three answers have arrived. They
// can come in any order, and a failed one still counts as arrived.
func (c *codexReplies) add(line []byte) bool {
	var m struct {
		ID     int             `json:"id"`
		Method string          `json:"method"`
		Result json.RawMessage `json:"result"`
	}
	if json.Unmarshal(line, &m) != nil || m.Method != "" {
		return false
	}
	switch m.ID {
	case 2:
		json.Unmarshal(m.Result, &struct{ Account any }{&c.account})
	case 3:
		json.Unmarshal(m.Result, &struct{ Data any }{&c.models})
	case 4:
		json.Unmarshal(m.Result, &struct{ Config any }{&c.configured})
	default:
		return false
	}
	c.seen++
	return c.seen == 3
}

func (c *codexReplies) details() Details {
	d := Details{Plan: codexPlan(c.account.Type, c.account.Plan)}
	def := Model{Name: "Default", Description: c.configured.Model}
	for _, x := range c.models {
		if x.Hidden || !modelName.MatchString(x.Model) {
			continue
		}
		var reported []string
		for _, e := range x.Efforts {
			reported = append(reported, e.Level)
		}
		m := Model{ID: x.Model, Name: x.DisplayName, Description: x.Description, Efforts: knownEfforts(reported), DefaultEffort: x.Effort}
		if c.configured.Effort != "" {
			m.DefaultEffort = c.configured.Effort
		}
		if x.Model == c.configured.Model || (c.configured.Model == "" && x.IsDefault) {
			def.Description = x.DisplayName + " · " + x.Description
			def.Efforts, def.DefaultEffort = m.Efforts, m.DefaultEffort
		}
		d.Models = append(d.Models, m)
	}
	if len(d.Models) > 0 {
		d.Models = append([]Model{def}, d.Models...)
	}
	return d
}

// codexPlan uses the names Codex itself shows for each plan.
func codexPlan(account, plan string) string {
	switch account {
	case "":
		return ""
	case "chatgpt":
	case "apiKey":
		return "API key"
	default:
		return "Cloud account"
	}
	switch plan {
	case "free":
		return "Free"
	case "go":
		return "Go"
	case "plus":
		return "Plus"
	case "prolite":
		return "Pro 100"
	case "pro":
		return "Pro 200"
	case "promax":
		return "Pro 500"
	case "team", "self_serve_business_prolite", "self_serve_business_usage_based":
		return "Business"
	case "business", "enterprise", "ent26", "enterprise_cbp_automation", "enterprise_cbp_usage_based":
		return "Enterprise"
	case "edu", "edu_plus", "edu_pro":
		return "Edu"
	}
	return "" // a plan this version does not know: show nothing rather than guess
}
