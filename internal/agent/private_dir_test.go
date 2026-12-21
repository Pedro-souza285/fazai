package agent

import (
	"errors"
	"io/fs"
	"testing"
	"testing/synctest"
	"time"
)

func TestRetryHeldRemove(t *testing.T) {
	errHeld := errors.New("held")
	errOther := errors.New("other")
	const never = 1 << 30
	limitTries := int(heldRemoveLimit / heldRemoveStep)
	for _, tc := range []struct {
		name     string
		first    error
		heldFor  int   // tries that still find the root held
		then     error // what remove returns after that
		refuseAt int   // the check that refuses (0: none)
		refusal  error
		tries    int // remove calls
		waits    int // steps slept
		want     []error
	}{
		{name: "not held", first: errOther, want: []error{errOther}},
		{name: "released", first: errHeld, heldFor: 3, tries: 4, waits: 4},
		{name: "vanished before remove", first: errHeld, heldFor: 1, then: fs.ErrNotExist, tries: 2, waits: 2},
		{name: "vanished before check", first: errHeld, heldFor: never, refuseAt: 2, refusal: fs.ErrNotExist, tries: 1, waits: 2},
		{name: "other error stops", first: errHeld, heldFor: 1, then: errOther, tries: 2, waits: 2, want: []error{errHeld, errOther}},
		{name: "refused check stops", first: errHeld, heldFor: never, refuseAt: 3, refusal: errOther, tries: 2, waits: 3, want: []error{errHeld, errOther}},
		{name: "limit", first: errHeld, heldFor: never, tries: limitTries, waits: limitTries, want: []error{errHeld}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				checks, tries := 0, 0
				start := time.Now()
				err := retryHeldRemove(tc.first,
					func(err error) bool { return errors.Is(err, errHeld) },
					func() error {
						checks++
						if checks == tc.refuseAt {
							return tc.refusal
						}
						return nil
					},
					func() error {
						tries++
						if tries <= tc.heldFor {
							return errHeld
						}
						return tc.then
					})
				if len(tc.want) == 0 && err != nil {
					t.Errorf("err = %v, want nil", err)
				}
				for _, want := range tc.want {
					if !errors.Is(err, want) {
						t.Errorf("err = %v, want it to report %v", err, want)
					}
				}
				if tries != tc.tries || checks != tc.waits {
					t.Errorf("tries = %d, checks = %d; want %d, %d", tries, checks, tc.tries, tc.waits)
				}
				if got, want := time.Since(start), time.Duration(tc.waits)*heldRemoveStep; got != want {
					t.Errorf("waited %v, want %v", got, want)
				}
			})
		})
	}
}
