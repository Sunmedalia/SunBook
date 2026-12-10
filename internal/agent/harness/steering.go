package harness

import (
	"strings"

	"sunbook/internal/agent/llm"
)

// QueuedInput is a user message submitted while a turn is running (Pi-style
// steering / follow-up queues).
type QueuedInput struct {
	Text         string
	ExtraContext []string
	Labels       []string
	// Meta carries optional caller-owned state (such as UI pinned attachment chips)
	// returned untouched by ClearQueues when a queued message is not delivered.
	Meta any
}

const (
	queueKindSteering = "steering"
	queueKindFollowUp = "follow_up"
)

// Steer queues a mid-run correction. The running turn skips any tool calls it
// has not started yet (each still gets a synthetic tool_result so the provider
// transcript stays valid) and injects the message before the next model call.
// It returns false when no turn is currently accepting queued input; callers
// should then send the text as a normal prompt.
func (s *Session) Steer(text string, extraContext, labels []string) bool {
	return s.SteerInput(QueuedInput{Text: text, ExtraContext: extraContext, Labels: labels})
}

// SteerInput queues a mid-run steering QueuedInput (preserving Meta for draft
// recovery if the turn stops before delivery).
func (s *Session) SteerInput(in QueuedInput) bool {
	return s.enqueue(queueKindSteering, in)
}

// FollowUp queues a message that is delivered only after the current turn
// would otherwise finish, continuing the same turn seamlessly. It returns false
// when no turn is currently accepting queued input.
func (s *Session) FollowUp(text string, extraContext, labels []string) bool {
	return s.FollowUpInput(QueuedInput{Text: text, ExtraContext: extraContext, Labels: labels})
}

// FollowUpInput queues a follow-up QueuedInput (preserving Meta for draft
// recovery if the turn stops before delivery).
func (s *Session) FollowUpInput(in QueuedInput) bool {
	return s.enqueue(queueKindFollowUp, in)
}

func (s *Session) enqueue(kind string, in QueuedInput) bool {
	text := strings.TrimSpace(in.Text)
	if text == "" {
		return false
	}
	in = QueuedInput{
		Text:         text,
		ExtraContext: append([]string(nil), in.ExtraContext...),
		Labels:       append([]string(nil), in.Labels...),
		Meta:         in.Meta,
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.acceptingQueue || s.closed {
		return false
	}
	if kind == queueKindSteering {
		s.steeringQueue = append(s.steeringQueue, in)
	} else {
		s.followUpQueue = append(s.followUpQueue, in)
	}
	return true
}

// PendingQueueCounts reports queued-but-undelivered steering and follow-up messages.
func (s *Session) PendingQueueCounts() (steering, followUp int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.steeringQueue), len(s.followUpQueue)
}

// ClearQueues removes and returns any undelivered queued messages (e.g. after
// a turn was cancelled or paused) so the UI can restore them as drafts.
func (s *Session) ClearQueues() (steering, followUp []QueuedInput) {
	s.mu.Lock()
	defer s.mu.Unlock()
	steering, followUp = s.steeringQueue, s.followUpQueue
	s.steeringQueue, s.followUpQueue = nil, nil
	return steering, followUp
}

func (s *Session) hasSteering() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.steeringQueue) > 0
}

func (s *Session) drainSteering() []QueuedInput {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.steeringQueue
	s.steeringQueue = nil
	return out
}

// takeQueuedOrClose is called when the turn would otherwise end. Under one lock
// it reports pending steering (left queued; the loop top delivers it after the
// budget gate), or pops one follow-up, or stops accepting queued input. This
// guarantees a concurrently enqueued message is either delivered by this turn
// or rejected (so the caller sends it as a new prompt), never lost.
func (s *Session) takeQueuedOrClose() (kind string, msgs []QueuedInput) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.steeringQueue) > 0 {
		return queueKindSteering, nil
	}
	if len(s.followUpQueue) > 0 {
		msgs = []QueuedInput{s.followUpQueue[0]}
		s.followUpQueue = s.followUpQueue[1:]
		return queueKindFollowUp, msgs
	}
	s.acceptingQueue = false
	return "", nil
}

func (s *Session) openQueue() {
	s.mu.Lock()
	s.steeringQueue, s.followUpQueue = nil, nil
	s.acceptingQueue = true
	s.mu.Unlock()
}

// requeueFront puts a dequeued batch back at the head of its queue (e.g. when
// persisting it failed) so it remains recoverable through ClearQueues.
func (s *Session) requeueFront(kind string, msgs []QueuedInput) {
	if len(msgs) == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if kind == queueKindSteering {
		s.steeringQueue = append(append([]QueuedInput(nil), msgs...), s.steeringQueue...)
	} else {
		s.followUpQueue = append(append([]QueuedInput(nil), msgs...), s.followUpQueue...)
	}
}

func (s *Session) closeQueue() {
	s.mu.Lock()
	s.acceptingQueue = false
	s.mu.Unlock()
}

// queuedUserMessage converts queued inputs into one persisted user message.
func queuedUserMessage(msgs []QueuedInput) llm.Message {
	var parts []llm.ContentPart
	for _, in := range msgs {
		for _, cb := range in.ExtraContext {
			if strings.TrimSpace(cb) != "" {
				parts = append(parts, llm.ContentPart{Type: "text", Text: cb})
			}
		}
	}
	var texts []string
	for _, in := range msgs {
		texts = append(texts, in.Text)
	}
	parts = append(parts, llm.ContentPart{Type: "text", Text: strings.Join(texts, "\n\n")})
	return llm.Message{Role: llm.RoleUser, Parts: parts}
}
