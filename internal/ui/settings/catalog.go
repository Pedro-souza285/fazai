package settings

import (
	"strings"

	"github.com/nathabonfim59/fazai/internal/core"
)

// catalog holds the per-agent model lists fetched on demand and the shared search query.
// pending coalesces duplicate ListModels calls until a reply arrives or retryModels forces
// a new request. Entries live only here: a reply never writes settings or touches Health.
type catalog struct {
	query   string
	entries map[core.AgentKind]*catalogEntry
	pending map[core.AgentKind]bool
}

type catalogEntry struct {
	loaded bool
	models []core.ModelInfo
	err    string
}

// CatalogView is what the picker renders for one agent: loading, the last answer and its
// error, the search matches, and the draft selection. Selected == "" is the CLI's own
// default and is kept distinct from every listed model ID. Health is the saved agent's
// check (literal Health.Claude) and is filled only when Saved — a model list never implies
// a login check, and other agents show their catalog Err or unchecked status instead.
type CatalogView struct {
	Agent               core.AgentKind
	Saved               bool   // Agent is the saved agent: the one Health.Claude describes
	Health              string // Saved only: literal Health.Claude ("" = the check passed)
	Loading             bool
	Loaded              bool
	Err                 string
	Query               string
	Models              []core.ModelInfo // every model returned for Agent
	Matches             []core.ModelInfo // Models filtered by Query
	Selected            string           // draft model ID; "" = CLI default
	DefaultSelected     bool             // Selected == ""
	SelectedUnavailable bool             // loaded without error, nonempty Selected not listed
}

// requestModels asks the controller for agent's models on demand. A request already in
// flight is not duplicated; retryModels forces a new one. Closed state never calls out.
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

// retryModels drops the last result and forces a fresh request, even one was already in
// flight (the earlier reply may have been lost). The answer arrives as EvModels.
func (s *state) retryModels(agent core.AgentKind) bool {
	if s.closed || s.ctl == nil {
		return false
	}
	agent = effectiveAgent(agent)
	if s.cat.entries != nil {
		delete(s.cat.entries, agent)
	}
	if s.cat.pending == nil {
		s.cat.pending = map[core.AgentKind]bool{}
	}
	s.cat.pending[agent] = true
	s.ctl.ListModels(agent)
	return true
}

// setModelQuery updates the shared model search text; matches are derived from it.
func (s *state) setModelQuery(q string) bool {
	if s.closed || s.cat.query == q {
		return false
	}
	s.cat.query = q
	return true
}

// catalogView derives the picker's view for agent. Matches follow Query and the latest
// reply; the default choice is never synthesized as a model ID.
func (s *state) catalogView(agent core.AgentKind) CatalogView {
	agent = effectiveAgent(agent)
	v := CatalogView{Agent: agent, Query: s.cat.query}
	if s.closed {
		return v
	}
	if s.form != nil {
		v.Selected = s.form.Model
	}
	if v.Saved = agent == s.savedAgent(); v.Saved {
		v.Health = s.agentHealth
	}
	v.Loading = s.cat.pending[agent]
	if e := s.cat.entries[agent]; e != nil {
		v.Loaded = e.loaded
		v.Err = e.err
		if len(e.models) > 0 {
			v.Models = append([]core.ModelInfo(nil), e.models...)
		}
	}
	v.Matches = filterModels(v.Models, v.Query)
	v.DefaultSelected = v.Selected == ""
	v.SelectedUnavailable = v.Loaded && v.Err == "" && !v.DefaultSelected && !containsModel(v.Models, v.Selected)
	return v
}

// filterModels keeps models whose name or exact ID contains q, ignoring case. An empty
// query returns every model; IDs are matched exactly as listed (provider/model included).
func filterModels(models []core.ModelInfo, q string) []core.ModelInfo {
	needle := strings.ToLower(strings.TrimSpace(q))
	var out []core.ModelInfo
	for _, m := range models {
		if needle == "" || strings.Contains(strings.ToLower(m.Name), needle) || strings.Contains(strings.ToLower(m.ID), needle) {
			out = append(out, m)
		}
	}
	return out
}

func containsModel(models []core.ModelInfo, id string) bool {
	for _, m := range models {
		if m.ID == id {
			return true
		}
	}
	return false
}

// applyModels routes an EvModels reply to its agent. A nil reply, a reply for an agent with
// no request in flight (wrong agent, duplicate, or late after switching) and anything after
// close are ignored. A stored reply copies the list so callers cannot mutate it and reports
// a change: the picker shows every agent's status, not only the draft agent's list.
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
	var models []core.ModelInfo
	if len(m.Models) > 0 {
		models = append([]core.ModelInfo(nil), m.Models...)
	}
	s.cat.entries[agent] = &catalogEntry{loaded: true, models: models, err: m.Err}
	delete(s.cat.pending, agent)
	return true
}
