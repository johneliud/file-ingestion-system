package storage

import "testing"

const fakeStorageLimit = 64 * 1024

func TestObjectStorageContractAgainstTheFake(t *testing.T) {
	store := newFakeObjectStorage(fakeStorageLimit)

	objectStorageContract(t, store)
}

func TestFakeObjectStorageImplementsObjectStorage(t *testing.T) {
	var _ ObjectStorage = newFakeObjectStorage(fakeStorageLimit)
}
