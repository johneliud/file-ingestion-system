package storage

import "testing"

// fakeStorageLimit bounds the contract suite when it runs against the in-memory fake.
const fakeStorageLimit = 64 * 1024

func TestObjectStorageContractAgainstTheFake(t *testing.T) {
	store := newFakeObjectStorage(fakeStorageLimit)

	objectStorageContract(t, store)
}

func TestFakeObjectStorageImplementsObjectStorage(t *testing.T) {
	var store ObjectStorage = newFakeObjectStorage(fakeStorageLimit)
	if store == nil {
		t.Fatal("compile-time check failed: the fake does not implement ObjectStorage")
	}
}
