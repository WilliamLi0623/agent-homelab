package sessionadmission

import "testing"

type instanceAdmissionAuthority interface {
	AdmissionRegistry() *Registry
	OwnsLeaseForDatabase(*Lease, string) bool
}

func TestZeroInstanceLockCannotAuthorizeEpochLease(t *testing.T) {
	var lock InstanceLock
	authority, ok := any(&lock).(interface {
		OwnsEpochLeaseForDatabase(*Lease, string, string, string) bool
	})
	if !ok {
		t.Fatal("missing epoch-bound instance admission authority")
	}
	lease, err := NewRegistry().TryAcquire("session", "epoch")
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	if authority.OwnsEpochLeaseForDatabase(lease, "controller.sqlite", "session", "epoch") {
		t.Fatal("zero lock authorized epoch lease")
	}
}

func TestZeroInstanceLockCannotSupplyAdmissionAuthority(t *testing.T) {
	var lock InstanceLock
	authority, ok := any(&lock).(instanceAdmissionAuthority)
	if !ok {
		t.Fatal("missing genuine instance/admission authority API")
	}
	if authority.AdmissionRegistry() != nil {
		t.Fatal("zero lock supplied a registry")
	}
	lease, err := NewRegistry().TryAcquire("session", "epoch")
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	if authority.OwnsLeaseForDatabase(lease, "controller.sqlite") {
		t.Fatal("zero lock authorized an unrelated lease")
	}
}
