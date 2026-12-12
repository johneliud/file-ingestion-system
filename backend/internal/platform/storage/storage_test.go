package storage

import "testing"

// fakeStorageLimit bounds the contract suite when it runs against the in-memory fake.
const fakeStorageLimit = 64 * 1024

func TestObjectStorageContractAgainstTheFake(t *testing.T) {
	store := newFakeObjectStorage(fakeStorageLimit)

	objectStorageContract(t, store)
}

func TestFakeObjectStorageImplementsObjectStorage(t *testing.T) {
	// The assignment is the assertion: the package stops compiling when the fake no longer implements the interface.
	var _ ObjectStorage = newFakeObjectStorage(fakeStorageLimit)
}
