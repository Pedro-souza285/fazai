package settings

import (
	"strings"

	"github.com/nathabonfim59/fazai/internal/core"
)

// catalog holds the per-agent model lists fetched on demand and the search query. pending
// coalesces duplicate ListModels calls until the one reply for that agent arrives; replies
// carry no request ID, so there is never a second request in flight for the same agent.
// Entries live only here: a reply never writes settings or touches Health.
type catalog struct {
	query   string
	entries map[core.AgentKind]*catalogEntry
	pending map[core.AgentKind]bool
}

// catalogEntry is one agent's latest reply. matches and ids are indexes derived when the
// reply or the query changes, so repeating catalogView neither copies nor scans models.
type catalogEntry struct {
	models  []core.ModelInfo
	matches []core.ModelInfo
	ids     map[string]struct{}
	err     string
}

func newCatalogEntry(models []core.ModelInfo, err, query string) *catalogEntry {
	copied := append([]core.ModelInfo(nil), models...)
	e := &catalogEntry{
		models: copied,
		ids:    make(map[string]struct{}, len(copied)),
		err:    err,
	}
	for _, m := range copied {
		e.ids[m.ID] = struct{}{}
	}
	e.filter(query)
	return e
}

func (e *catalogEntry) filter(query string) {
	e.matches = filterModels(e.models, query)
}

func (c *catalog) setQuery(q string) {
	c.query = q
	for _, e := range c.entries {
		e.filter(q)
	}
}

// CatalogView is what the picker renders for one agent: loading, the last answer and its
// error, the search matches, and — only when Agent is the draft agent — the draft selection.
// Selected == "" is the CLI's own default and is kept distinct from every listed model ID.
// Models and Matches are cached slices: callers must not mutate them. Health is the literal
// Health.Claude for the saved agent, but only when HealthChecked says that check was made for
// this agent; a model list never implies a login check.
type CatalogView struct {
	Agent               core.AgentKind
	Saved               bool   // Agent is the saved agent: the one Health.Claude describes
	HealthChecked       bool   // Health is a check of Agent; false means unchecked
	Health              string // HealthChecked only: literal Health.Claude ("" = the check passed)
	Loading             bool
	Loaded              bool
	Err                 string
	Query               string
	Models              []core.ModelInfo // every model returned for Agent
	Matches             []core.ModelInfo // Models filtered by Query
	Selected            string           // draft agent only: draft model ID; "" = CLI default
	DefaultSelected     bool             // draft agent only: Selected == ""
	SelectedUnavailable bool             // draft agent only: loaded without error, Selected not listed
}

// requestModels asks the controller for agent's models on demand. A request already in
// flight is not duplicated. Closed state never calls out.
func (s *state) requestModels(agent core.AgentKind) bool {
	if s.closed || s.ctl == nil {
		return false
	}
	agent = effectiveAgent(agent)
	if s.cat.pending[agent] {
		return false
	}
	if s.cat.pending == nil {
		s.cat.pending = map[core.AgentKind]bool{}
	}
	s.cat.pending[agent] = true
	s.ctl.ListModels(agent)
	return true
}

// retryModels drops the last result and forces a fresh request. While one is already in
// flight it does nothing: same-agent replies carry no request ID, so a second request could
// not be told from the first. The answer arrives as EvModels.
func (s *state) retryModels(agent core.AgentKind) bool {
	if s.closed || s.ctl == nil {
		return false
	}
	agent = effectiveAgent(agent)
	if s.cat.pending[agent] {
		return false
	}
	delete(s.cat.entries, agent)
	return s.requestModels(agent)
}

// setModelQuery updates the model search text and reindexes the cached matches once.
func (s *state) setModelQuery(q string) bool {
	if s.closed || s.cat.query == q {
		return false
	}
	s.cat.setQuery(q)
	return true
}

// catalogView is the picker's view for agent. Selection fields stay zero unless agent is the
// draft agent, so one agent's model never spills into another's row.
func (s *state) catalogView(agent core.AgentKind) CatalogView {
	agent = effectiveAgent(agent)
	v := CatalogView{Agent: agent, Query: s.cat.query}
	if s.closed {
		return v
	}
	draft := s.form != nil && effectiveAgent(s.form.Agent) == agent
	if draft {
		v.Selected = s.form.Model
		v.DefaultSelected = v.Selected == ""
	}
	v.Saved = agent == s.savedAgent()
	if v.Saved && s.agentHealthFor == agent {
		v.HealthChecked = true
		v.Health = s.agentHealth
	}
	v.Loading = s.cat.pending[agent]
	if e := s.cat.entries[agent]; e != nil {
		v.Loaded = true
		v.Err = e.err
		v.Models = e.models
		v.Matches = e.matches
		if draft && v.Err == "" && !v.DefaultSelected {
			_, ok := e.ids[v.Selected]
			v.SelectedUnavailable = !ok
		}
	}
	return v
}

// filterModels keeps models whose name or exact ID contains q, ignoring case. An empty
// query returns every model; IDs are matched exactly as listed (provider/model included).
func filterModels(models []core.ModelInfo, q string) []core.ModelInfo {
	needle := strings.ToLower(strings.TrimSpace(q))
	if needle == "" {
		return models
	}
	var out []core.ModelInfo
	for _, m := range models {
		if strings.Contains(strings.ToLower(m.Name), needle) || strings.Contains(strings.ToLower(m.ID), needle) {
			out = append(out, m)
		}
	}
	return out
}

// applyModels routes an EvModels reply to its agent. A nil reply, a reply for an agent with
// no request in flight (wrong agent, duplicate, or late after retry) and anything after close
// are ignored. A stored reply copies the list so callers cannot mutate it and reports a
// change: the picker shows every agent's status, not only the draft agent's list.
func (s *state) applyModels(m *core.ModelList) bool {
	if s.closed || m == nil {
		return false
	}
	agent := effectiveAgent(m.Agent)
	if !s.cat.pending[agent] {
		return false
	}
	if s.cat.entries == nil {
		s.cat.entries = map[core.AgentKind]*catalogEntry{}
	}
	s.cat.entries[agent] = newCatalogEntry(m.Models, m.Err, s.cat.query)
	delete(s.cat.pending, agent)
	return true
}
