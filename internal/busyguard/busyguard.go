// Package busyguard is the one answer to "is this inference unit mid-request?", asked
// before an operator action stops or restarts it (#461). It is pure: it folds a
// /slots read into a Verdict and words the refusal and the warning. Reading /slots
// is the caller's, through the inference client (ADR-0014).
//
// Busy refuses (the operator can override with --force), Idle proceeds, and Unknown
// (an unreadable /slots) warns and proceeds: an unread slot list is never a
// refusal, the same typed-Unknown rule every probe in this repo follows.
package busyguard

import (
	"fmt"

	"github.com/MatrixMagician/VillaStraylight/internal/metrics"
)

// Verdict is the guard's answer for one unit serving Model.
type Verdict struct {
	// Model is the model the unit serves, for the message.
	Model string
	// Busy is true when Active slots are processing a request.
	Busy   bool
	Active int
	// Unknown is true when /slots could not be read.
	Unknown bool
}

// Check folds one /slots read (ok=false means unreadable) for the unit serving model.
func Check(model string, slots []metrics.Slot, ok bool) Verdict {
	if !ok {
		return Verdict{Model: model, Unknown: true}
	}
	n := metrics.ActiveSlots(slots)
	return Verdict{Model: model, Busy: n > 0, Active: n}
}

// Guard is the shared check every unit-stopping inference verb runs: it reads the
// unit through probe unless force is set, and reports whether to proceed. A Busy
// verdict stops (the caller words it with Refusal), an Unknown one is handed to warn
// and proceeds, an idle one proceeds silently. A nil warn drops the warning.
func Guard(force bool, probe func() Verdict, warn func(string)) (v Verdict, proceed bool) {
	if force {
		return Verdict{}, true
	}
	v = probe()
	if w := v.Warning(); w != "" && warn != nil {
		warn(w)
	}
	return v, !v.Busy
}

// Refusal is the refuse-with-remediation line for a Busy verdict. withForce names
// --force, for a caller that has the flag; the dashboard has none.
func (v Verdict) Refusal(withForce bool) string {
	noun := "requests"
	if v.Active == 1 {
		noun = "request"
	}
	s := fmt.Sprintf("%s is mid-request: %d %s generating; stopping it now would cut the stream", v.Model, v.Active, noun)
	if withForce {
		return s + " — wait for it to finish, or re-run with --force to interrupt it"
	}
	return s + " — wait for it to finish and try again"
}

// Warning is the line for an Unknown verdict, and empty for any other.
func (v Verdict) Warning() string {
	if !v.Unknown {
		return ""
	}
	return fmt.Sprintf("WARN: could not read %s's /slots, so a request in flight cannot be ruled out; proceeding", v.Model)
}
