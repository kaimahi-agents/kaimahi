package app

import (
	"errors"
	"sync/atomic"
	"testing"
)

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
