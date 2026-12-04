package localteam

import (
	"encoding/json"
	"os"
	"sort"
	"sync"
	"time"

	"github.com/blackcode-ch/tmx-go/internal/runner/local"
)

type Result struct {
	FitSmoke          bool                   `json:"fit_smoke,omitempty"`
	PeakModelRequests int                    `json:"peak_model_requests"`
	Model             string                 `json:"model"`
	Thread            string                 `json:"thread_id"`
	Stop              string                 `json:"stop"`
	Success           bool                   `json:"success"`
	Error             string                 `json:"error,omitempty"`
	Rounds            int                    `json:"rounds"`
	Mails             int                    `json:"mails"`
	WallSeconds       float64                `json:"wall_seconds"`
	UsefulTokens      *int                   `json:"useful_output_tokens"`
	UsefulRate        *float64               `json:"useful_tokens_per_wall_second"`
	Total             SeatMetrics            `json:"team"`
	Seats             map[string]SeatMetrics `json:"seats"`
}

type SeatMetrics struct {
	SeatID           string   `json:"seat_id,omitempty"`
	WallSeconds      float64  `json:"wall_seconds"`
	Turns            int      `json:"model_turns"`
	Calls            int      `json:"tool_calls"`
	Sent             int      `json:"mails_sent"`
	Received         int      `json:"mails_received"`
	CompletionTokens *int     `json:"completion_tokens"`
	UsefulTokens     *int     `json:"useful_output_tokens"`
	UsefulRate       *float64 `json:"useful_tokens_per_wall_second"`
	ModelSeconds     float64  `json:"model_request_seconds"`
	ToolsSeconds     float64  `json:"tool_seconds"`
	PromptSeconds    *float64 `json:"prompt_seconds"`
	GenerateSeconds  *float64 `json:"generating_seconds"`
	WaitSeconds      *float64 `json:"waiting_seconds"`
}

type counters struct {
	SeatMetrics
	prompt, generate                    float64
	tokens, tokenSamples, timingSamples int
	lastReplyTokens                     *int
	edges                               []requestEdge
}

type requestEdge struct {
	at    time.Time
	delta int
}

type turnKey struct{ seat, turn string }

type telemetry struct {
	edges []requestEdge
	mu    sync.Mutex
	seats map[string]*counters
	turns map[turnKey]*counters
}

func newTelemetry() *telemetry {
	return &telemetry{seats: make(map[string]*counters), turns: make(map[turnKey]*counters)}
}

func (m *telemetry) seat(id string) *counters {
	if m.seats[id] == nil {
		m.seats[id] = &counters{}
	}
	return m.seats[id]
}

func (m *telemetry) turn(id, turn string) *counters {
	key := turnKey{id, turn}
	if m.turns[key] == nil {
		m.turns[key] = &counters{}
	}
	return m.turns[key]
}

func (m *telemetry) finish(id, turn string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	key := turnKey{id, turn}
	pending := m.turns[key]
	if pending == nil {
		return
	}
	delete(m.turns, key)
	seat := m.seat(id)
	seat.merge(*pending)
	seat.lastReplyTokens = pending.lastReplyTokens
	m.edges = append(m.edges, pending.edges...)
}

func (m *telemetry) model(id, turn string, sample local.ModelSample) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.turn(id, turn)
	s.edges = append(s.edges, requestEdge{sample.Started, 1}, requestEdge{sample.Started.Add(sample.Wall), -1})
	s.Turns++
	s.ModelSeconds += sample.Wall.Seconds()
	if sample.PromptMS != nil && sample.GenerateMS != nil {
		s.timingSamples++
		s.prompt += *sample.PromptMS / 1000
		s.generate += *sample.GenerateMS / 1000
	}
	if sample.CompletionTokens != nil {
		s.tokenSamples++
		s.tokens += *sample.CompletionTokens
	}
	if sample.FinalReply {
		s.lastReplyTokens = nil
		if sample.CompletionTokens != nil {
			visible := max(0, *sample.CompletionTokens-sample.ReasoningTokens)
			s.lastReplyTokens = &visible
		}
	}
}

func (m *telemetry) tool(id, turn string, duration time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.turn(id, turn)
	s.Calls++
	s.ToolsSeconds += duration.Seconds()
}

func (m *telemetry) sent(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.seat(id).Sent++
}

func (m *telemetry) received(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.seat(id).Received++
}

func (c *counters) merge(s counters) {
	c.Turns += s.Turns
	c.Calls += s.Calls
	c.Sent += s.Sent
	c.Received += s.Received
	c.ModelSeconds += s.ModelSeconds
	c.ToolsSeconds += s.ToolsSeconds
	c.prompt += s.prompt
	c.generate += s.generate
	c.timingSamples += s.timingSamples
	c.tokens += s.tokens
	c.tokenSamples += s.tokenSamples
}

func (s counters) metrics(wall float64) SeatMetrics {
	s.WallSeconds = wall
	if s.tokenSamples == s.Turns {
		s.CompletionTokens = &s.tokens
	}
	if s.timingSamples == s.Turns {
		s.PromptSeconds, s.GenerateSeconds = &s.prompt, &s.generate
		waiting := max(0, wall-s.prompt-s.generate-s.ToolsSeconds)
		s.WaitSeconds = &waiting
	}
	if s.UsefulTokens != nil && wall > 0 {
		rate := float64(*s.UsefulTokens) / wall
		s.UsefulRate = &rate
	}
	return s.SeatMetrics
}

// peak is called with the telemetry lock held, or after all fit replies have arrived.
func (m *telemetry) peak() int {
	sort.Slice(m.edges, func(i, j int) bool {
		a, b := m.edges[i], m.edges[j]
		if a.at.Equal(b.at) {
			return a.delta < b.delta
		}
		return a.at.Before(b.at)
	})
	active, peak := 0, 0
	for _, edge := range m.edges {
		active += edge.delta
		peak = max(peak, active)
	}
	return peak
}

func (t *team) summarize() {
	m := t.telemetry
	m.mu.Lock()
	defer m.mu.Unlock()
	t.result.PeakModelRequests = m.peak()
	var total counters
	for role, agent := range t.seats {
		s := m.seat(agent.ID)
		s.SeatID = agent.ID
		useful := 0
		s.UsefulTokens = &useful
		if role == integrator && t.result.Success && !t.result.FitSmoke {
			s.UsefulTokens = s.lastReplyTokens
		}
		t.result.Seats[role] = s.metrics(t.result.WallSeconds)
		total.merge(*s)
	}
	useful := 0
	total.UsefulTokens = &useful
	if t.result.Success {
		total.UsefulTokens = t.result.Seats[integrator].UsefulTokens
	}
	t.result.Total = total.metrics(t.result.WallSeconds)
	if t.result.FitSmoke && t.result.PeakModelRequests > 1 {
		// Aggregate phase durations overlap. Per-seat time splits remain meaningful.
		t.result.Total.WaitSeconds = nil
	}
	t.result.UsefulTokens, t.result.UsefulRate = t.result.Total.UsefulTokens, t.result.Total.UsefulRate
}

func writeJSON(root *os.Root, name string, result Result) error {
	data, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return err
	}
	// Publish the collection marker only after the complete JSON is on disk.
	const staging = ".team-result.tmp"
	if err := root.WriteFile(staging, append(data, '\n'), 0600); err != nil {
		return err
	}
	return root.Rename(staging, name)
}
