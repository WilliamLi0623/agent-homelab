package sessionruntime

import (
	"context"
	"errors"
	"net/netip"
	"testing"
	"time"
)

// Observed live: the helper stage ran ~3 s after network_enabled released the
// link, before the guest had a DHCP lease. The read-only address probe must be
// repeated until the lease appears, within a bounded settle window.
func TestProbeBootstrapGuestAddressRetriesUntilLeaseAppears(t *testing.T) {
	t.Parallel()
	restore := bootstrapGuestAddressSettleForTest(time.Second, time.Millisecond)
	defer restore()
	calls := 0
	want := BootstrapGuestIPv4ProbeResult{Address: netip.MustParseAddr("192.0.2.40")}
	got, err := probeBootstrapGuestAddressUntilSettled(context.Background(), func(context.Context) (BootstrapGuestIPv4ProbeResult, error) {
		calls++
		if calls < 3 {
			return BootstrapGuestIPv4ProbeResult{}, errBootstrapGuestAddressPendingForTest()
		}
		return want, nil
	})
	if err != nil || got != want || calls != 3 {
		t.Fatalf("probe = %+v, %v after %d calls; want the lease after 3 read-only probes", got, err, calls)
	}
}

func TestProbeBootstrapGuestAddressStopsAtSettleBound(t *testing.T) {
	t.Parallel()
	restore := bootstrapGuestAddressSettleForTest(30*time.Millisecond, time.Millisecond)
	defer restore()
	calls := 0
	_, err := probeBootstrapGuestAddressUntilSettled(context.Background(), func(context.Context) (BootstrapGuestIPv4ProbeResult, error) {
		calls++
		return BootstrapGuestIPv4ProbeResult{}, errBootstrapGuestAddressPendingForTest()
	})
	if !errors.Is(err, ErrBootstrapGuestAddress) || calls < 2 {
		t.Fatalf("err = %v after %d calls; want the typed address error after bounded retries", err, calls)
	}
}

func TestProbeBootstrapGuestAddressHonorsCancellation(t *testing.T) {
	t.Parallel()
	restore := bootstrapGuestAddressSettleForTest(time.Minute, 10*time.Millisecond)
	defer restore()
	ctx, cancel := context.WithCancel(context.Background())
	calls := 0
	_, err := probeBootstrapGuestAddressUntilSettled(ctx, func(context.Context) (BootstrapGuestIPv4ProbeResult, error) {
		calls++
		cancel()
		return BootstrapGuestIPv4ProbeResult{}, errBootstrapGuestAddressPendingForTest()
	})
	if !errors.Is(err, ErrBootstrapGuestAddress) || calls != 1 {
		t.Fatalf("err = %v after %d calls; want no retry after cancellation", err, calls)
	}
}

func errBootstrapGuestAddressPendingForTest() error {
	return errors.Join(ErrBootstrapGuestAddress, errBootstrapGuestAddressPending)
}

// Only a guest that answered without a lease is waited for; any other probe
// failure (ownership, configuration, console) is returned at once.
func TestProbeBootstrapGuestAddressDoesNotRetryDefiniteFailures(t *testing.T) {
	t.Parallel()
	restore := bootstrapGuestAddressSettleForTest(time.Minute, time.Millisecond)
	defer restore()
	calls := 0
	_, err := probeBootstrapGuestAddressUntilSettled(context.Background(), func(context.Context) (BootstrapGuestIPv4ProbeResult, error) {
		calls++
		return BootstrapGuestIPv4ProbeResult{}, ErrBootstrapGuestAddress
	})
	if !errors.Is(err, ErrBootstrapGuestAddress) || calls != 1 {
		t.Fatalf("err = %v after %d calls; want one probe for a definite failure", err, calls)
	}
}

func TestBootstrapGuestAddressParserReportsMissingLeaseAsPending(t *testing.T) {
	t.Parallel()
	markers := [3]string{"__CODEX_GUESTADDR_00_BEGIN__", "__CODEX_GUESTADDR_00_IP__", "__CODEX_GUESTADDR_00_END__"}
	parser := bootstrapGuestAddressOutputParser{markers: markers}
	_, complete, err := parser.consume([]byte(markers[0] + "\r\r\n" + markers[1] + "\r\r\n" + markers[2] + "\r\r\n"))
	if complete || !errors.Is(err, ErrBootstrapGuestAddress) || !errors.Is(err, errBootstrapGuestAddressPending) {
		t.Fatalf("consume() complete=%t err=%v; want a pending-lease address error", complete, err)
	}
	parser = bootstrapGuestAddressOutputParser{markers: markers}
	if _, _, err := parser.consume([]byte(markers[0] + "\n8.8.8.8/24\n")); !errors.Is(err, ErrBootstrapGuestAddress) || errors.Is(err, errBootstrapGuestAddressPending) {
		t.Fatalf("public address err = %v; want a definite address error", err)
	}
}
