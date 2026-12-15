package app

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func TestBridgeNodeRejectsOrdinaryHosts(t *testing.T) {
	t.Setenv(bridgeSelector, "")
	for _, step := range []string{BridgeNodeStep, "cluster"} {
		if !errors.Is(bridgeUp(nil, UpOptions{Step: step}), errInvalidGuest) {
			t.Fatal("missing bundle accepted")
		}
		if !errors.Is(bridgeUp(nil, UpOptions{Step: step, OfflineBundle: "nonexistent", CredentialMount: "bad"}), errInvalidGuest) {
			t.Fatal("invalid mount accepted")
		}
	}
}
func TestBridgeCacheInspectFailure(t *testing.T) {
	rows := []offlineImageRow{{Component: "first"}, {Component: "second"}, {Component: "third"}}
	for _, parallel := range []bool{false, true} {
		err1 := errors.New("first failed")
		err2 := errors.New("second failed")
		var count atomic.Int32
		got := inspectInOrder(rows, parallel, func(row offlineImageRow) error {
			count.Add(1)
			switch row.Component {
			case "first":
				return err1
			case "second":
				return err2
			}
			return nil
		})
		if got != err1 || parallel && count.Load() != 3 || !parallel && count.Load() != 1 {
			t.Fatal("cache rejection or join failed")
		}
		if err := inspectInOrder(rows, parallel, func(row offlineImageRow) error { return nil }); err != nil {
			t.Fatal(err)
		}
	}
}

func TestBridgeObservation(t *testing.T) {
	known := map[string]string{"a": "first", "b": "second"}
	for _, raw := range []string{"a first live True", "a first live True\nb replaced live True", "a first live True\nb second deleting True", "a first live True\nb second live True\na first live True", "a first live True\nb second live True False", ""} {
		if ready, err := checkBridgeSet(known, []byte(raw)); err == nil || ready {
			t.Errorf("invalid observation accepted %q", raw)
		}
	}
	for _, status := range []string{"", "False", "Unknown", "True"} {
		ready, err := checkBridgeSet(known, []byte("extra other live True\na first live True\nb second live "+status))
		if err != nil || ready != (status == "True") {
			t.Fatal("unexpected establishment result")
		}
	}
}

func TestBridgeObservationTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		parent, cancel := context.WithCancel(context.Background())
		defer cancel()
		start := time.Now()
		err := waitForBridgeSet(parent, map[string]string{"a": "first"}, func(ctx context.Context) ([]byte, error) {
			select {
			case <-ctx.Done():
				return nil, errors.New("inspection interrupted")
			case <-time.After(121 * time.Second):
				t.Fatal("in-flight inspection survived the wait deadline")
				return nil, nil
			}
		})
		if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) != 120*time.Second || parent.Err() != nil {
			t.Fatalf("wait error %v after %v, parent error %v", err, time.Since(start), parent.Err())
		}
	})
}
