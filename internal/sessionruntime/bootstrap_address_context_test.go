package sessionruntime

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestGuestAddressSettlePreservesCanceledCause(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_, err := probeBootstrapGuestAddressUntilSettled(ctx, func(context.Context) (BootstrapGuestIPv4ProbeResult, error) {
		cancel()
		return BootstrapGuestIPv4ProbeResult{}, errBootstrapGuestAddressPendingForTest()
	})
	if !errors.Is(err, ErrBootstrapGuestAddress) || !errors.Is(err, context.Canceled) {
		t.Fatalf("settle error = %v; want address failure and cancellation identity", err)
	}
}

func TestGuestAddressSettleBoundsSlowProbeContext(t *testing.T) {
	t.Parallel()
	restore := bootstrapGuestAddressSettleForTest(20*time.Millisecond, time.Millisecond)
	defer restore()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	parentDeadline, _ := ctx.Deadline()
	calls := 0
	_, err := probeBootstrapGuestAddressUntilSettled(ctx, func(probeCtx context.Context) (BootstrapGuestIPv4ProbeResult, error) {
		calls++
		deadline, bounded := probeCtx.Deadline()
		if !bounded || !deadline.Before(parentDeadline) {
			t.Error("probe received the parent timeout instead of the shorter settle deadline")
			return BootstrapGuestIPv4ProbeResult{}, ErrBootstrapGuestAddress
		}
		<-probeCtx.Done()
		return BootstrapGuestIPv4ProbeResult{}, errBootstrapGuestAddressPendingForTest()
	})
	if calls != 1 || !errors.Is(err, ErrBootstrapGuestAddress) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("slow probe calls=%d error=%v; want one bounded probe and deadline identity", calls, err)
	}
}

func TestGuestAddressSettleDoesNotProbeAlreadyCanceledContext(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	calls := 0
	_, err := probeBootstrapGuestAddressUntilSettled(ctx, func(context.Context) (BootstrapGuestIPv4ProbeResult, error) {
		calls++
		return BootstrapGuestIPv4ProbeResult{}, errBootstrapGuestAddressPendingForTest()
	})
	if calls != 0 || !errors.Is(err, context.Canceled) || !errors.Is(err, ErrBootstrapGuestAddress) {
		t.Fatalf("pre-canceled context: calls=%d error=%v; want no probe and typed cancellation", calls, err)
	}
}

func TestGuestAddressResolverPreservesCanceledCauseWithoutConsoleRequest(t *testing.T) {
	options := &bootstrapGuestAddressConsoleOptions{}
	runtime, server := newBootstrapGuestAddressRuntime(t, options)
	defer server.Close()
	resolver, err := newBootstrapAddressSSHConfigResolver(runtime, "/usr/bin/ssh")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = resolver(ctx, options.binding, SSHMaterial{})
	if !errors.Is(err, context.Canceled) || !errors.Is(err, ErrBootstrapGuestAddress) {
		t.Fatalf("resolver error=%v; want address and cancellation causes", err)
	}
	if options.configCalls != 0 || options.consolePosts != 0 {
		t.Fatalf("canceled resolution made config=%d console=%d requests", options.configCalls, options.consolePosts)
	}
}
