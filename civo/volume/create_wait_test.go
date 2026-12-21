package volume

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/civo/civogo"
)

func TestWaitForVolumeCreate(t *testing.T) {
	timeoutErr := fmt.Errorf("%w: problem connecting to the API", civogo.TimeoutError)
	notFound := fmt.Errorf("%w: gone", civogo.DatabaseVolumeNotFoundError)
	zeroMatches := fmt.Errorf("%w: none", civogo.ZeroMatchesError)
	hardErr := errors.New("volume read failed")

	type read struct {
		status string
		err    error
	}
	tests := []struct {
		name         string
		prefer       time.Duration
		timeout      time.Duration
		poll         time.Duration
		notFoundGrace time.Duration
		emptyLimit   int
		cancelAfter  time.Duration
		seq          []read
		wantErr      bool
		wantAccepted bool
		wantErrIs    error
		repeat       int
	}{
		{
			name:    "available before prefer window",
			prefer:  time.Minute,
			timeout: time.Minute,
			poll:    5 * time.Millisecond,
			seq: []read{
				{status: "creating"},
				{status: "available"},
			},
		},
		{
			name:    "creating accepted after prefer window",
			prefer:  15 * time.Millisecond,
			timeout: time.Minute,
			poll:    5 * time.Millisecond,
			seq: []read{
				{status: "creating"},
				{status: "creating"},
				{status: "creating"},
				{status: "creating"},
			},
			wantAccepted: true,
		},
		{
			name:    "transient then available",
			prefer:  time.Minute,
			timeout: time.Minute,
			poll:    5 * time.Millisecond,
			seq: []read{
				{err: timeoutErr},
				{status: "available"},
			},
		},
		{
			name:    "many timeouts keep waiting",
			prefer:  time.Minute,
			timeout: time.Minute,
			poll:    5 * time.Millisecond,
			seq: []read{
				{err: timeoutErr},
				{err: timeoutErr},
				{err: timeoutErr},
				{status: "available"},
			},
		},
		{
			name:    "empty status then available",
			prefer:  time.Minute,
			timeout: time.Minute,
			poll:    5 * time.Millisecond,
			seq: []read{
				{status: ""},
				{status: "available"},
			},
		},
		{
			name:    "unexpected status fails",
			prefer:  time.Minute,
			timeout: time.Minute,
			poll:    5 * time.Millisecond,
			seq: []read{
				{status: "failed"},
			},
			wantErr: true,
		},
		{
			name:          "not found fails after grace",
			prefer:        time.Minute,
			timeout:       time.Minute,
			poll:          5 * time.Millisecond,
			notFoundGrace: time.Millisecond,
			seq: []read{
				{err: notFound},
			},
			wantErr: true,
		},
		{
			name:          "zero matches then available within grace",
			prefer:        time.Minute,
			timeout:       time.Minute,
			poll:          5 * time.Millisecond,
			notFoundGrace: time.Minute,
			seq: []read{
				{err: zeroMatches},
				{err: zeroMatches},
				{status: "available"},
			},
		},
		{
			name:    "non-transient error fails",
			prefer:  time.Minute,
			timeout: time.Minute,
			poll:    5 * time.Millisecond,
			seq: []read{
				{err: hardErr},
			},
			wantErr: true,
		},
		{
			name:        "context cancellation fails",
			prefer:      time.Minute,
			timeout:     time.Minute,
			poll:        5 * time.Millisecond,
			cancelAfter: 20 * time.Millisecond,
			seq: []read{
				{status: "creating"},
			},
			wantErr:   true,
			wantErrIs: context.Canceled,
		},
		{
			name:    "create timeout shorter than prefer window accepts creating",
			prefer:  time.Minute,
			timeout: 40 * time.Millisecond,
			poll:    5 * time.Millisecond,
			seq: []read{
				{status: "creating"},
			},
			wantAccepted: true,
			repeat:       40,
		},
		{
			name:    "empty status at deadline fails",
			prefer:  time.Minute,
			timeout: 40 * time.Millisecond,
			poll:    5 * time.Millisecond,
			seq: []read{
				{status: ""},
			},
			wantErr: true,
		},
		{
			name:       "consecutive empty status fails before deadline",
			prefer:     time.Minute,
			timeout:    time.Minute,
			poll:       5 * time.Millisecond,
			emptyLimit: 3,
			seq: []read{
				{status: ""},
				{status: ""},
				{status: ""},
			},
			wantErr: true,
		},
		{
			name:    "creating then empty status at deadline accepts creating",
			prefer:  time.Minute,
			timeout: 40 * time.Millisecond,
			poll:    5 * time.Millisecond,
			seq: []read{
				{status: "creating"},
				{status: ""},
			},
			wantAccepted: true,
		},
		{
			name:    "creating then transient error at deadline accepts creating",
			prefer:  time.Minute,
			timeout: 40 * time.Millisecond,
			poll:    5 * time.Millisecond,
			seq: []read{
				{status: "creating"},
				{err: timeoutErr},
			},
			wantAccepted: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			oldPrefer := volumeCreatePreferAvailable
			oldPoll := volumeCreatePollInterval
			oldGrace := volumeCreateNotFoundGrace
			oldEmpty := volumeCreateEmptyStatusLimit
			volumeCreatePreferAvailable = tt.prefer
			volumeCreatePollInterval = tt.poll
			if tt.notFoundGrace > 0 {
				volumeCreateNotFoundGrace = tt.notFoundGrace
			}
			if tt.emptyLimit > 0 {
				volumeCreateEmptyStatusLimit = tt.emptyLimit
			}
			defer func() {
				volumeCreatePreferAvailable = oldPrefer
				volumeCreatePollInterval = oldPoll
				volumeCreateNotFoundGrace = oldGrace
				volumeCreateEmptyStatusLimit = oldEmpty
			}()

			runs := tt.repeat
			if runs == 0 {
				runs = 1
			}
			for n := 0; n < runs; n++ {
				i := 0
				find := func(string) (*civogo.Volume, error) {
					r := tt.seq[i]
					if i < len(tt.seq)-1 {
						i++
					}
					if r.err != nil {
						return nil, r.err
					}
					return &civogo.Volume{Status: r.status}, nil
				}

				ctx, cancel := context.WithTimeout(context.Background(), tt.timeout)
				if tt.cancelAfter > 0 {
					cancel()
					ctx, cancel = context.WithCancel(context.Background())
					time.AfterFunc(tt.cancelAfter, cancel)
				}

				accepted, err := waitForVolumeCreate(ctx, find, "vol-1")
				cancel()
				if (err != nil) != tt.wantErr {
					t.Fatalf("run %d: error = %v, wantErr %v", n+1, err, tt.wantErr)
				}
				if tt.wantErrIs != nil && !errors.Is(err, tt.wantErrIs) {
					t.Fatalf("run %d: error = %v, want %v", n+1, err, tt.wantErrIs)
				}
				if accepted != tt.wantAccepted {
					t.Fatalf("run %d: acceptedCreating = %v, want %v", n+1, accepted, tt.wantAccepted)
				}
			}
		})
	}
}
