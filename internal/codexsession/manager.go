package codexsession

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"sort"
	"sync"
	"time"
)

const sessionNoticeBuffer = 256

// skippedTextNotice stands in the queue for the live text that did not fit.
const skippedTextNotice = "some live output was skipped because it was not read in time; the saved conversation has the full text after the turn ends"

type RoutePin struct {
	Mode       string    `json:"mode"`
	Provider   string    `json:"provider"`
	Model      string    `json:"model"`
	Effort     string    `json:"effort"`
	Generation uint64    `json:"generation"`
	CreatedAt  time.Time `json:"createdAt"`
}

type SessionNotice struct {
	Event     *Event           `json:"event,omitempty"`
	Approval  *ApprovalRequest `json:"approval,omitempty"`
	Error     string           `json:"error,omitempty"`
	Supported bool             `json:"supported,omitempty"`
	// Replayed marks a turn/started that AttachStream reports as the state of the
	// session. It does not say whose message the turn answers.
	Replayed bool `json:"replayed,omitempty"`
}

type ManagedSession struct {
	Thread AppServerThread
	Pin    RoutePin
	// Notices is written only under SessionManager.mu, and read by one stream.
	Notices chan SessionNotice
	// Messages of the running turn that lost text. No more of their text is
	// queued, so that the page never shows a message with a hole in it.
	skippedItems           map[string]struct{}
	lastCompletedTurnID    string
	lastCompleted          Event
	activeTurnID           string
	turnStarting           bool
	completedWhileStarting string
	turnStateUnknown       bool
}

type pendingApproval struct {
	request    ServerRequest
	approval   ApprovalRequest
	arrival    uint64
	thread     string
	responding bool
}

// SessionManager keeps only routing pins and pending approval callbacks in
// memory. Conversation history remains owned by App Server.
type SessionManager struct {
	client *AppServerClient
	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}

	mu        sync.RWMutex
	closed    bool
	sessions  map[string]*ManagedSession
	approvals map[string]pendingApproval
	arrivals  uint64
}

func NewSessionManager(client *AppServerClient) (*SessionManager, error) {
	if client == nil || client.protocol == nil {
		return nil, errors.New("App Server client is required")
	}
	if err := client.protocol.Start(); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	manager := &SessionManager{
		client: client, ctx: ctx, cancel: cancel, done: make(chan struct{}),
		sessions: make(map[string]*ManagedSession), approvals: make(map[string]pendingApproval),
	}
	go manager.dispatch()
	return manager, nil
}

func (m *SessionManager) CreateThread(ctx context.Context, options ThreadStartOptions, pin RoutePin) (*ManagedSession, error) {
	if options.ModelProvider != pin.Provider || options.Model != pin.Model || options.Effort != pin.Effort {
		return nil, errors.New("thread options do not match the route pin")
	}
	thread, err := m.client.StartThread(ctx, options)
	if err != nil {
		return nil, err
	}
	return m.RegisterThread(thread, pin)
}

func (m *SessionManager) RegisterThread(thread AppServerThread, pin RoutePin) (*ManagedSession, error) {
	if thread.ID == "" || thread.ThreadSource == nil || *thread.ThreadSource != sessionUIServiceName {
		return nil, errors.New("thread is not marked as a local Codex session UI thread")
	}
	if (pin.Mode != "normal" && pin.Mode != "quota_fallback") || pin.Provider == "" || pin.Model == "" || pin.Effort == "" || thread.ModelProvider != pin.Provider || thread.Model != pin.Model || thread.ReasoningEffort == nil || *thread.ReasoningEffort != pin.Effort {
		return nil, errors.New("thread metadata does not match its route pin")
	}
	if pin.CreatedAt.IsZero() {
		pin.CreatedAt = time.Now().UTC()
	}
	session := &ManagedSession{Thread: thread, Pin: pin, Notices: make(chan SessionNotice, sessionNoticeBuffer)}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil, errors.New("session manager is closed")
	}
	if _, exists := m.sessions[thread.ID]; exists {
		return nil, errors.New("thread is already registered")
	}
	m.sessions[thread.ID] = session
	return session, nil
}

func RoutePinFromThread(thread AppServerThread) (RoutePin, error) {
	if thread.ThreadSource == nil || *thread.ThreadSource != sessionUIServiceName || thread.ID == "" || thread.ReasoningEffort == nil {
		return RoutePin{}, errors.New("thread does not contain trusted local session route metadata")
	}
	pin := RoutePin{Provider: thread.ModelProvider, Model: thread.Model, Effort: *thread.ReasoningEffort}
	switch {
	case thread.ModelProvider == "openai" && thread.Model == "gpt-6.3-astra" && *thread.ReasoningEffort == "medium":
		pin.Mode = "normal"
	case thread.ModelProvider == "osc" && thread.Model == "muse-spark-1.3-contributor" && *thread.ReasoningEffort == "xhigh":
		pin.Mode = "quota_fallback"
	default:
		return RoutePin{}, errors.New("thread provider/model/effort tuple is not a known session route")
	}
	if thread.CreatedAt > 0 {
		pin.CreatedAt = time.Unix(thread.CreatedAt, 0).UTC()
	}
	return pin, nil
}

// mayBeRecovered leaves out, before any further request, a listed thread that
// another client started or whose route is not one of this version's. A field
// that the App Server did not report decides nothing.
func mayBeRecovered(thread AppServerThread) bool {
	if thread.Originator != nil && *thread.Originator != sessionUIServiceName {
		return false
	}
	if thread.ThreadSource != nil {
		return *thread.ThreadSource == sessionUIServiceName
	}
	if thread.Model == "" || thread.ReasoningEffort == nil {
		return true
	}
	marker := sessionUIServiceName
	thread.ThreadSource = &marker
	_, err := RoutePinFromThread(thread)
	return err == nil
}

// RecoverListedThreads registers the threads that this client started before a
// restart. The marker decides, and thread/list does not report it (see
// ListThreads), so it is taken from thread/read. A thread whose route is not known
// to this version is left out: a pin is never guessed.
func (m *SessionManager) RecoverListedThreads(ctx context.Context) ([]*ManagedSession, error) {
	var recovered []*ManagedSession
	cursor := ""
	seenCursors := make(map[string]struct{})
	for {
		page, err := m.client.ListThreads(ctx, 100, cursor)
		if err != nil {
			return nil, err
		}
		for _, thread := range page.Threads {
			if !mayBeRecovered(thread) {
				continue
			}
			if thread.ThreadSource == nil {
				if thread, err = m.client.ReadThread(ctx, thread.ID); err != nil {
					return nil, err
				}
			}
			pin, err := RoutePinFromThread(thread)
			if err != nil {
				continue
			}
			resumed, err := m.client.ResumeThread(ctx, thread.ID)
			if err != nil {
				return nil, err
			}
			if resumed.ModelProvider != pin.Provider || resumed.Model != pin.Model || resumed.ReasoningEffort == nil || *resumed.ReasoningEffort != pin.Effort || resumed.ThreadSource == nil || *resumed.ThreadSource != sessionUIServiceName {
				return nil, errors.New("resumed App Server thread changed its route metadata")
			}
			session, err := m.RegisterThread(resumed, pin)
			if err != nil {
				if existing := m.Get(thread.ID); existing != nil && existing.Pin.Provider == pin.Provider && existing.Pin.Model == pin.Model && existing.Pin.Effort == pin.Effort {
					session = existing
				} else {
					return nil, err
				}
			}
			recovered = append(recovered, session)
		}
		if page.NextCursor == "" {
			return recovered, nil
		}
		if _, exists := seenCursors[page.NextCursor]; exists {
			return nil, errors.New("App Server thread list repeated a pagination cursor")
		}
		seenCursors[page.NextCursor] = struct{}{}
		cursor = page.NextCursor
	}
}

func (m *SessionManager) Get(threadID string) *ManagedSession {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.sessions[threadID]
}

func (m *SessionManager) List() []*ManagedSession {
	m.mu.RLock()
	defer m.mu.RUnlock()
	sessions := make([]*ManagedSession, 0, len(m.sessions))
	for _, session := range m.sessions {
		sessions = append(sessions, session)
	}
	sort.Slice(sessions, func(i, j int) bool { return sessions[i].Pin.CreatedAt.After(sessions[j].Pin.CreatedAt) })
	return sessions
}

func (m *SessionManager) ResumeThread(ctx context.Context, threadID string) (*ManagedSession, error) {
	m.mu.RLock()
	session := m.sessions[threadID]
	m.mu.RUnlock()
	if session == nil {
		return nil, errors.New("thread is not registered with this local session manager")
	}
	thread, err := m.client.ResumeThread(ctx, threadID)
	if err != nil {
		return nil, err
	}
	if thread.ThreadSource == nil || *thread.ThreadSource != sessionUIServiceName || thread.ModelProvider != session.Pin.Provider || thread.Model != session.Pin.Model || thread.ReasoningEffort == nil || *thread.ReasoningEffort != session.Pin.Effort {
		return nil, errors.New("resumed thread metadata does not match its pinned route")
	}
	return session, nil
}

func (m *SessionManager) StartTurn(ctx context.Context, threadID, text string) (Turn, error) {
	session := m.Get(threadID)
	if session == nil {
		return Turn{}, errors.New("thread is not registered with this local session manager")
	}
	m.mu.Lock()
	if session.turnStarting || session.activeTurnID != "" || session.turnStateUnknown {
		m.mu.Unlock()
		return Turn{}, errors.New("session has an active or ambiguous turn outcome")
	}
	session.turnStarting = true
	m.mu.Unlock()
	turn, err := m.client.StartTurn(ctx, threadID, text)
	m.mu.Lock()
	session.turnStarting = false
	if err == nil {
		if session.completedWhileStarting == turn.ID {
			session.completedWhileStarting = ""
		} else {
			session.activeTurnID = turn.ID
		}
	} else {
		session.turnStateUnknown = true
	}
	m.mu.Unlock()
	return turn, err
}

func (m *SessionManager) InterruptTurn(ctx context.Context, threadID, turnID string) error {
	session := m.Get(threadID)
	if session == nil {
		return errors.New("thread is not registered with this local session manager")
	}
	m.mu.RLock()
	active := session.activeTurnID == turnID && !session.turnStarting
	m.mu.RUnlock()
	if !active {
		return errors.New("turn is not the active turn for this session")
	}
	return m.client.InterruptTurn(ctx, threadID, turnID)
}

func (m *SessionManager) RespondApproval(ctx context.Context, approval ApprovalRequest, decision string) error {
	key := string(approval.RequestID)
	m.mu.Lock()
	pending, ok := m.approvals[key]
	if !ok || pending.thread != approval.ThreadID || approval.Method != pending.request.Method {
		m.mu.Unlock()
		return errors.New("approval request is no longer pending for this thread")
	}
	if pending.responding {
		m.mu.Unlock()
		return errors.New("approval response is already in progress")
	}
	result, err := BuildApprovalResponse(pending.request.Method, pending.request.Params, decision)
	if err != nil {
		m.mu.Unlock()
		return err
	}
	pending.responding = true
	m.approvals[key] = pending
	m.mu.Unlock()
	err = m.client.Respond(ctx, pending.request, result)
	m.mu.Lock()
	defer m.mu.Unlock()
	if errors.Is(err, errResponseNotWritten) {
		m.releaseApproval(key)
		return err
	}
	// After a failed write the App Server may have the answer, so it is not
	// offered again: a second one could differ from the first.
	delete(m.approvals, key)
	return err
}

// releaseApproval makes an approval answerable again after an answer that was
// never written. The end of its turn may have removed it in the meantime. A stream
// that was attached during the answer has left it out, so it is reported again; a
// page that already shows it recognizes the identifier. The caller holds m.mu.
func (m *SessionManager) releaseApproval(key string) {
	pending, ok := m.approvals[key]
	if !ok {
		return
	}
	pending.responding = false
	m.approvals[key] = pending
	if session := m.sessions[pending.thread]; session != nil && !m.closed {
		session.enqueue(SessionNotice{Approval: &pending.approval, Supported: true})
	}
}

func (m *SessionManager) RespondApprovalID(ctx context.Context, threadID, publicID, decision string) error {
	rawID, err := base64.RawURLEncoding.DecodeString(publicID)
	if err != nil || !json.Valid(rawID) || string(rawID) == "null" {
		return errors.New("approval identifier is invalid")
	}
	m.mu.RLock()
	pending, ok := m.approvals[string(rawID)]
	m.mu.RUnlock()
	if !ok || pending.thread != threadID {
		return errors.New("approval request is no longer pending for this thread")
	}
	approval, err := ParseApprovalRequest(pending.request)
	if err != nil {
		return err
	}
	return m.RespondApproval(ctx, approval, decision)
}

func (m *SessionManager) Close() {
	m.cancel()
	<-m.done
}

func (m *SessionManager) dispatch() {
	defer close(m.done)
	events := m.client.Events()
	requests := m.client.ServerRequests()
	for events != nil || requests != nil {
		select {
		case <-m.ctx.Done():
			m.closeSessions()
			return
		case event, ok := <-events:
			if !ok {
				events = nil
				continue
			}
			m.forwardEvent(event)
		case request, ok := <-requests:
			if !ok {
				requests = nil
				continue
			}
			m.forwardRequest(request)
		}
	}
	m.closeSessionsWithError("Codex App Server disconnected; the session outcome may be incomplete")
}

func (m *SessionManager) forwardEvent(event Event) {
	if !isPublicSessionEvent(event.Method) {
		return
	}
	threadID := eventThreadID(event.Params)
	if threadID == "" {
		return
	}
	copy := event
	copy.Params = append(json.RawMessage(nil), event.Params...)
	m.mu.Lock()
	defer m.mu.Unlock()
	session := m.sessions[threadID]
	if session == nil {
		return
	}
	session.enqueue(SessionNotice{Event: &copy})
	if event.Method != "turn/completed" {
		return
	}
	session.skippedItems = nil
	turnID := eventTurnID(event.Params)
	if turnID == "" {
		return
	}
	if session.turnStarting {
		session.completedWhileStarting = turnID
	}
	if session.activeTurnID == turnID {
		session.activeTurnID = ""
	}
	session.lastCompletedTurnID, session.lastCompleted = turnID, copy
	// Nothing waits for these answers any more.
	for key, pending := range m.approvals {
		if pending.thread == threadID && pending.approval.TurnID == turnID {
			delete(m.approvals, key)
		}
	}
}

// AttachStream prepares the queue for a new event stream. What an earlier stream
// took with it is gone, so the end of the last turn, the running turn and the
// approvals that wait for an answer are queued again unless they still are. They
// come first, because the missing notices are older than those in the queue. Every
// turn start is marked as replayed: the turn began before this stream, and possibly
// for another page.
func (m *SessionManager) AttachStream(threadID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	session := m.sessions[threadID]
	if session == nil || m.closed {
		return
	}
	pending := make(map[string]pendingApproval)
	for key, approval := range m.approvals {
		if approval.thread == threadID && !approval.responding {
			pending[key] = approval
		}
	}
	completed, started := session.lastCompletedTurnID, session.activeTurnID
	var queued []SessionNotice
	for _, notice := range session.drain() {
		if notice.Approval != nil && notice.Supported {
			key := string(notice.Approval.RequestID)
			if _, waits := pending[key]; !waits {
				continue
			}
			delete(pending, key)
		}
		if notice.Event != nil {
			switch turnID := eventTurnID(notice.Event.Params); {
			case notice.Event.Method == "turn/completed" && turnID == completed:
				completed = ""
			case notice.Event.Method == "turn/started" && turnID == started:
				started = ""
			}
			notice.Replayed = notice.Event.Method == "turn/started"
		}
		queued = append(queued, notice)
	}
	var missing []SessionNotice
	if completed != "" {
		event := session.lastCompleted
		missing = append(missing, SessionNotice{Event: &event})
	}
	if started != "" {
		params, _ := json.Marshal(map[string]any{"threadId": threadID, "turn": map[string]string{"id": started, "status": "inProgress"}})
		missing = append(missing, SessionNotice{Event: &Event{Method: "turn/started", Params: params}, Replayed: true})
	}
	lost := make([]pendingApproval, 0, len(pending))
	for _, approval := range pending {
		lost = append(lost, approval)
	}
	sort.Slice(lost, func(i, j int) bool { return lost[i].arrival < lost[j].arrival })
	for _, approval := range lost {
		missing = append(missing, SessionNotice{Approval: &approval.approval, Supported: true})
	}
	session.refill(append(missing, queued...))
}

func (m *SessionManager) forwardRequest(request ServerRequest) {
	var thread struct {
		ThreadID string `json:"threadId"`
	}
	_ = json.Unmarshal(request.Params, &thread)
	if thread.ThreadID == "" {
		_ = m.client.Reject(m.ctx, request, -32602, "server request is missing its thread identifier")
		return
	}
	approval, parseErr := ParseApprovalRequest(request)
	m.mu.Lock()
	session := m.sessions[thread.ThreadID]
	// Requests and events come through separate queues, so the turn may be over.
	if session != nil && parseErr == nil && (approval.TurnID == "" || approval.TurnID != session.lastCompletedTurnID) {
		m.arrivals++
		m.approvals[string(request.ID)] = pendingApproval{request: request, approval: approval, arrival: m.arrivals, thread: thread.ThreadID}
	}
	m.mu.Unlock()
	if session == nil {
		_ = m.client.Reject(m.ctx, request, -32001, "thread is not managed by the local session UI")
		return
	}
	notice := SessionNotice{Approval: &approval, Supported: parseErr == nil}
	if parseErr != nil {
		notice.Error = parseErr.Error()
		if err := m.client.Reject(m.ctx, request, -32000, "approval request is not supported by the local session UI"); err != nil {
			notice.Error = "unsupported approval request could not be rejected"
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	session.enqueue(notice)
}

func (m *SessionManager) closeSessions() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return
	}
	m.closed = true
	for _, session := range m.sessions {
		close(session.Notices)
	}
}

func (m *SessionManager) closeSessionsWithError(message string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return
	}
	m.closed = true
	for _, session := range m.sessions {
		session.enqueue(SessionNotice{Error: message})
		close(session.Notices)
	}
}

// enqueue never blocks and never ends the stream. Without a reader, or with a slow
// one, live text gives way to turn events, approvals and errors: the history has
// the text once the turn has ended, but nothing else reports the others.
func (s *ManagedSession) enqueue(notice SessionNotice) {
	if len(s.skippedItems) > 0 {
		if _, skipped := s.skippedItems[deltaItemID(notice)]; skipped {
			return
		}
	}
	select {
	case s.Notices <- notice:
	default:
		s.refill(append(s.drain(), notice))
	}
}

func (s *ManagedSession) drain() []SessionNotice {
	var notices []SessionNotice
	for {
		select {
		case notice := <-s.Notices:
			notices = append(notices, notice)
		default:
			return notices
		}
	}
}

// refill fills the queue, which the caller has just drained, in order.
func (s *ManagedSession) refill(notices []SessionNotice) {
	if room := cap(s.Notices); len(notices) > room {
		kept := make([]SessionNotice, 0, room)
		for _, notice := range notices {
			if notice.Error == skippedTextNotice {
				continue
			}
			if notice.Event == nil || notice.Event.Method != "item/agentMessage/delta" {
				kept = append(kept, notice)
				continue
			}
			if itemID := deltaItemID(notice); itemID != "" {
				if s.skippedItems == nil {
					s.skippedItems = make(map[string]struct{})
				}
				s.skippedItems[itemID] = struct{}{}
			}
		}
		// The oldest go next. AttachStream brings back those that still count.
		if len(kept) >= room {
			kept = kept[len(kept)-room+1:]
		}
		notices = append([]SessionNotice{{Error: skippedTextNotice}}, kept...)
	}
	for _, notice := range notices {
		s.Notices <- notice
	}
}

func deltaItemID(notice SessionNotice) string {
	if notice.Event == nil || notice.Event.Method != "item/agentMessage/delta" {
		return ""
	}
	var params struct {
		ItemID string `json:"itemId"`
	}
	_ = json.Unmarshal(notice.Event.Params, &params)
	return params.ItemID
}

func eventTurnID(params json.RawMessage) string {
	var event struct {
		Turn struct {
			ID string `json:"id"`
		} `json:"turn"`
	}
	_ = json.Unmarshal(params, &event)
	return event.Turn.ID
}

func isPublicSessionEvent(method string) bool {
	switch method {
	case "item/agentMessage/delta", "turn/started", "turn/completed":
		return true
	default:
		return false
	}
}

func eventThreadID(params json.RawMessage) string {
	var envelope struct {
		ThreadID string `json:"threadId"`
	}
	if len(params) == 0 || json.Unmarshal(params, &envelope) != nil {
		return ""
	}
	return envelope.ThreadID
}
