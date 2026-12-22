package orchestrator

import (
	"strings"
	"time"
	"unicode"
)

const (
	// errorRepeatInterval is how long an identical error stays suppressed
	// after it was logged.
	errorRepeatInterval = time.Hour
	// maxLoggedError bounds one logged error in bytes.
	maxLoggedError = 1024
)

// errorJournal decides which errors of repeated passes are worth a log line:
// a message is due when it is new or was last logged at least
// errorRepeatInterval ago. Messages name their attempt, so each attempt is
// reported on its own. It holds, per message, the time it was last logged.
type errorJournal map[string]time.Time

// fresh returns the messages due at now, in order, each bounded to one line.
// Expired entries are dropped, so the journal holds one interval at most. An
// error that disappears and returns within the interval is not repeated: an
// attempt alternating between two errors must not log on every pass.
func (j errorJournal) fresh(now time.Time, errs []error) []string {
	for message, logged := range j {
		if now.Sub(logged) >= errorRepeatInterval {
			delete(j, message)
		}
	}
	var due []string
	for _, err := range errs {
		message := loggedError(err)
		if _, repeated := j[message]; repeated {
			continue
		}
		j[message] = now
		due = append(due, message)
	}
	return due
}

// loggedError keeps an error to one bounded line. Its text is the one the
// platform clients produce, which already omits reply bodies and credentials.
func loggedError(err error) string {
	message := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, err.Error())
	if len(message) > maxLoggedError {
		message = strings.ToValidUTF8(message[:maxLoggedError], "")
	}
	return message
}
