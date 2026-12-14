package main

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestAStopSignalIsACleanExitWhateverErrorTheWaitReturns(t *testing.T) {
	waitErr := fmt.Errorf("enrol: %w", status.Error(codes.Canceled, "context canceled while waiting for connections to become ready"))
	live := context.Background()
	stopped, stop := context.WithCancel(context.Background())
	stop()
	if !failed(live, waitErr) {
		t.Error("a canceled status with no stop signal is a failure")
	}
	if failed(stopped, waitErr) {
		t.Error("after a stop signal the canceled status is a clean exit")
	}
	if failed(stopped, nil) || failed(live, nil) {
		t.Error("no error is never a failure")
	}
	if failed(live, context.Canceled) {
		t.Error("context.Canceled is a clean exit")
	}
	if !failed(live, errors.New("not enrolled")) {
		t.Error("an ordinary failure is a failure")
	}
}
