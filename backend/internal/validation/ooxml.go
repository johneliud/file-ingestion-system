package validation

import (
	"bytes"
	"compress/flate"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"

	"github.com/johneliud/file-ingestion-system/backend/internal/platform/storage"
)

// ZIP signatures; an OOXML package is a ZIP archive, so it must open with a local-file header and close with a central directory.
const (
	zipLocalHeaderSignature           = "PK\x03\x04"
	zipCentralDirectorySignature      = "PK\x01\x02"
	zipEndOfCentralDirectorySignature = "PK\x05\x06"
)

// The fixed part of each ZIP record, in bytes.
const (
	zipLocalHeaderBytes           = 30
	zipDirectoryHeaderBytes       = 46
	zipEndOfCentralDirectoryBytes = 22
)

// The compression methods ECMA-376 allows inside a package.
const (
	zipStoreMethod   = 0
	zipDeflateMethod = 8
)

// The flag bits of a local header that matter here: bit 0 marks an encrypted entry, bit 3 an entry that ends with a data descriptor.
const (
	zipEncryptedFlag      = 0x01
	zipDataDescriptorFlag = 0x08
)

// The ZIP64 sentinels; a bounded upload never needs ZIP64, so they mark a malformed or hostile record.
const (
	zip16Sentinel = 0xFFFF
	zip32Sentinel = 0xFFFFFFFF
)

// Per-record bounds that keep a crafted directory entry from forcing a large allocation.
const (
	zipMaxEntryNameBytes    = 512
	zipMaxEntryExtraBytes   = 4096
	zipMaxEntryCommentBytes = 4096
	zipMaxDirectoryEntries  = zip16Sentinel
)

// contentTypesEntry is the package part every OOXML format must carry.
const contentTypesEntry = "[Content_Types].xml"

// zipTailWindowBytes holds the stream tail needed to anchor the end-of-central-directory record: the record itself plus the longest comment the format allows.
const zipTailWindowBytes = 64<<10 + zipEndOfCentralDirectoryBytes

// errArchiveDirectoryEnd marks the end of the central directory, which the following end-of-central-directory record announces.
var errArchiveDirectoryEnd = errors.New("end of central directory")

// zipDirectoryEntry is one central-directory record, which carries the sizes a local header may leave zero when the entry ends with a data descriptor.
type zipDirectoryEntry struct {
	name           string
	method         uint16
	compressedSize int64
	inflatedSize   int64
	offset         int64
}

// zipTrailer is the end-of-central-directory record that anchors an archive.
type zipTrailer struct {
	entries int
	offset  int64
	size    int64
}

// archiveVerifier walks one stored OOXML object in bounded passes.
type archiveVerifier struct {
	store         storage.ObjectStorage
	key           string
	bytesLimit    int64
	inflatedLimit int64
	ratioLimit    float64
}

// verifyArchive validates a stored OOXML object in three bounded passes through the storage interface: hash and anchor the trailer, parse the central directory, then walk and inflate the local entries.
func (v Validator) verifyArchive(ctx context.Context, store storage.ObjectStorage, key, wantSHA256 string) error {
	verifier := &archiveVerifier{
		store:         store,
		key:           key,
		bytesLimit:    v.MaxStoredBytes,
		inflatedLimit: v.MaxUncompressedZipBytes,
		ratioLimit:    v.MaxZipCompressionRatio,
	}

	trailer, err := verifier.scanTrailer(ctx, wantSHA256)
	if err != nil {
		return err
	}

	entries, err := verifier.readDirectory(ctx, trailer)
	if err != nil {
		return err
	}
	if !hasContentTypesEntry(entries) {
		return fmt.Errorf("%w: the archive has no %q entry", ErrInvalidArchive, contentTypesEntry)
	}

	return verifier.walkEntries(ctx, entries, trailer)
}

// boundedObject bounds one pass over a stored object and closes it when the pass is done.
type boundedObject struct {
	*boundedReader
	closer io.Closer
}

// Close closes the stored object the pass read from.
func (b boundedObject) Close() error {
	return b.closer.Close()
}

// read opens the stored object for one pass; the caller must close it.
func (a *archiveVerifier) read(ctx context.Context) (io.ReadCloser, error) {
	return storedObject(ctx, a.store, a.key)
}

// readBound opens the stored object for a pass that must stay inside the size limit, which a re-read of the object cannot take for granted.
func (a *archiveVerifier) readBound(ctx context.Context) (io.ReadCloser, error) {
	reader, err := a.read(ctx)
	if err != nil {
		return nil, err
	}

	return boundedObject{boundedReader: &boundedReader{source: reader, limit: a.bytesLimit}, closer: reader}, nil
}

// failRead maps a read failure in a pass: an object that grew past the limit is a size failure, anything else is a corrupt structure.
func (a *archiveVerifier) failRead(err error, detail string) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, ErrTooLarge) {
		return fmt.Errorf("stored object holds more than %d bytes: %w", a.bytesLimit, ErrTooLarge)
	}

	return fmt.Errorf("%w: %s", ErrInvalidArchive, detail)
}

// scanTrailer streams the whole object once, hashing it and keeping only the bounded tail needed to anchor the trailer record a ZIP must end with.
func (a *archiveVerifier) scanTrailer(ctx context.Context, wantSHA256 string) (zipTrailer, error) {
	reader, err := a.read(ctx)
	if err != nil {
		return zipTrailer{}, err
	}
	// The pass reports every failure through its error, so a close failure cannot change the verdict.
	defer func() { _ = reader.Close() }()

	digester := sha256.New()
	tail := make([]byte, 0, zipTailWindowBytes)
	chunk := make([]byte, streamChunkBytes)
	limited := &boundedReader{source: reader, limit: a.bytesLimit}
	for {
		read, readErr := io.ReadFull(limited, chunk)
		if read > 0 {
			// SHA-256 hashing has no failure state to report, so the digest is always usable.
			_, _ = digester.Write(chunk[:read])
			tail = appendTail(tail, chunk[:read], zipTailWindowBytes)
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) || errors.Is(readErr, io.ErrUnexpectedEOF) {
				break
			}
			if errors.Is(readErr, ErrTooLarge) {
				return zipTrailer{}, fmt.Errorf("stored object holds more than %d bytes: %w", a.bytesLimit, ErrTooLarge)
			}
			return zipTrailer{}, fmt.Errorf("read stored object: %w", readErr)
		}
	}

	if err := compareDigest(hex.EncodeToString(digester.Sum(nil)), wantSHA256); err != nil {
		return zipTrailer{}, err
	}

	return parseEndOfCentralDirectory(tail)
}

// parseEndOfCentralDirectory finds the trailer record at the very end of the stream and requires its comment length to cover the bytes after it, so a record that only looks like the end of the file is rejected.
func parseEndOfCentralDirectory(tail []byte) (zipTrailer, error) {
	for start := len(tail) - zipEndOfCentralDirectoryBytes; start >= 0; start-- {
		if !bytes.Equal(tail[start:start+4], []byte(zipEndOfCentralDirectorySignature)) {
			continue
		}
		record := tail[start : start+zipEndOfCentralDirectoryBytes]
		commentLength := int64(binary.LittleEndian.Uint16(record[20:22]))
		if commentLength != int64(len(tail)-start)-zipEndOfCentralDirectoryBytes {
			continue
		}

		return parseTrailerFields(record)
	}

	return zipTrailer{}, fmt.Errorf("%w: the object does not end with an end-of-central-directory record", ErrInvalidArchive)
}

// parseTrailerFields decodes the record and rejects the ZIP64 sentinels and a multi-disk archive, neither of which an OOXML package is.
func parseTrailerFields(record []byte) (zipTrailer, error) {
	if binary.LittleEndian.Uint16(record[4:6]) != 0 || binary.LittleEndian.Uint16(record[6:8]) != 0 {
		return zipTrailer{}, fmt.Errorf("%w: the archive spans multiple disks", ErrInvalidArchive)
	}

	trailer := zipTrailer{
		entries: int(binary.LittleEndian.Uint16(record[10:12])),
		offset:  int64(binary.LittleEndian.Uint32(record[16:20])),
		size:    int64(binary.LittleEndian.Uint32(record[12:16])),
	}
	if trailer.entries == zip16Sentinel || trailer.offset == zip32Sentinel || trailer.size == zip32Sentinel {
		return zipTrailer{}, fmt.Errorf("%w: the trailer relies on ZIP64 extensions", ErrInvalidArchive)
	}

	return trailer, nil
}

// readDirectory parses the central directory, whose sizes are what let the walk inflate entries whose local headers end with a data descriptor.
func (a *archiveVerifier) readDirectory(ctx context.Context, trailer zipTrailer) ([]zipDirectoryEntry, error) {
	reader, err := a.readBound(ctx)
	if err != nil {
		return nil, err
	}
	// The pass reports every failure through its error, so a close failure cannot change the verdict.
	defer func() { _ = reader.Close() }()

	if err := skipBytes(reader, trailer.offset); err != nil {
		return nil, a.failRead(err, "the central directory offset is past the end of the object")
	}

	directory := &countingReader{source: io.LimitReader(reader, trailer.size)}
	entries := make([]zipDirectoryEntry, 0, 8)
	for {
		var entry zipDirectoryEntry
		if err := a.readDirectoryEntry(directory, &entry); err != nil {
			if errors.Is(err, errArchiveDirectoryEnd) {
				break
			}
			return nil, err
		}
		entries = append(entries, entry)
		if len(entries) > zipMaxDirectoryEntries {
			return nil, fmt.Errorf("%w: the central directory lists more than %d entries", ErrInvalidArchive, zipMaxDirectoryEntries)
		}
	}

	if directory.count != trailer.size {
		return nil, fmt.Errorf("%w: the central directory holds %d bytes, want %d", ErrInvalidArchive, directory.count, trailer.size)
	}
	if len(entries) != trailer.entries {
		return nil, fmt.Errorf("%w: the central directory lists %d entries, want %d", ErrInvalidArchive, len(entries), trailer.entries)
	}

	return entries, nil
}

// readDirectoryEntry reads one directory record into entry, or reports errArchiveDirectoryEnd when the next record closes the directory.
func (a *archiveVerifier) readDirectoryEntry(reader io.Reader, entry *zipDirectoryEntry) error {
	header := make([]byte, zipDirectoryHeaderBytes)
	if _, err := io.ReadFull(reader, header); err != nil {
		if errors.Is(err, io.EOF) {
			return errArchiveDirectoryEnd
		}
		return a.failRead(err, "the central directory is truncated")
	}

	switch {
	case bytes.Equal(header[:4], []byte(zipCentralDirectorySignature)):
	case bytes.Equal(header[:4], []byte(zipEndOfCentralDirectorySignature)):
		return errArchiveDirectoryEnd
	default:
		return fmt.Errorf("%w: a record carries neither the directory nor the end-of-directory signature", ErrInvalidArchive)
	}

	nameLength := int(binary.LittleEndian.Uint16(header[28:30]))
	extraLength := int(binary.LittleEndian.Uint16(header[30:32]))
	commentLength := int(binary.LittleEndian.Uint16(header[32:34]))
	if nameLength > zipMaxEntryNameBytes || extraLength > zipMaxEntryExtraBytes || commentLength > zipMaxEntryCommentBytes {
		return fmt.Errorf("%w: a directory record declares an unbounded name or metadata field", ErrInvalidArchive)
	}
	if binary.LittleEndian.Uint16(header[34:36]) != 0 {
		return fmt.Errorf("%w: the archive spans multiple disks", ErrInvalidArchive)
	}

	name, err := readField(reader, nameLength)
	if err != nil {
		return a.failRead(err, "an entry name is truncated")
	}
	if err := skipBytes(reader, int64(extraLength+commentLength)); err != nil {
		return a.failRead(err, "entry metadata is truncated")
	}

	method := binary.LittleEndian.Uint16(header[10:12])
	if method != zipStoreMethod && method != zipDeflateMethod {
		return fmt.Errorf("%w: entry %q uses compression method %d outside store and deflate", ErrInvalidArchive, name, method)
	}

	*entry = zipDirectoryEntry{
		name:           string(name),
		method:         method,
		compressedSize: int64(binary.LittleEndian.Uint32(header[20:24])),
		inflatedSize:   int64(binary.LittleEndian.Uint32(header[24:28])),
		offset:         int64(binary.LittleEndian.Uint32(header[42:46])),
	}
	if entry.compressedSize == zip32Sentinel || entry.inflatedSize == zip32Sentinel || entry.offset == zip32Sentinel {
		return fmt.Errorf("%w: entry %q relies on ZIP64 extensions", ErrInvalidArchive, entry.name)
	}

	return nil
}

// walkEntries walks the local entries in directory order, inflating each under the limits, so an archive that only claims small sizes is still caught.
func (a *archiveVerifier) walkEntries(ctx context.Context, entries []zipDirectoryEntry, trailer zipTrailer) error {
	reader, err := a.readBound(ctx)
	if err != nil {
		return err
	}
	// The pass reports every failure through its error, so a close failure cannot change the verdict.
	defer func() { _ = reader.Close() }()

	position := &countingReader{source: reader}
	inflated := int64(0)
	compressed := int64(0)
	for _, entry := range entries {
		// The data descriptor a streaming writer leaves after the entry data sits between an entry and the next local header, so the walk advances to the offset the directory records.
		if entry.offset < position.count {
			return fmt.Errorf("%w: entry %q starts at %d, before the stream reached %d", ErrInvalidArchive, entry.name, entry.offset, position.count)
		}
		if err := skipBytes(position, entry.offset-position.count); err != nil {
			return a.failRead(err, fmt.Sprintf("the stream runs past the local header of entry %q", entry.name))
		}
		if err := a.validateLocalHeader(position, &entry); err != nil {
			return err
		}

		written, err := a.inflateEntry(position, entry)
		if err != nil {
			return err
		}
		inflated += written
		compressed += entry.compressedSize
		if inflated > a.inflatedLimit {
			return fmt.Errorf("%w: the archive inflates past %d bytes", ErrArchiveTooLarge, a.inflatedLimit)
		}
	}

	if position.count > trailer.offset {
		return fmt.Errorf("%w: the entries end at %d, past the central directory at %d", ErrInvalidArchive, position.count, trailer.offset)
	}
	if compressed > 0 && float64(inflated)/float64(compressed) > a.ratioLimit {
		return fmt.Errorf("%w: the archive inflates %d bytes from %d compressed ones", ErrArchiveTooLarge, inflated, compressed)
	}

	return nil
}

// validateLocalHeader checks the local header that opens the entry and skips its name and metadata, which is where a mismatched or truncated archive is caught.
func (a *archiveVerifier) validateLocalHeader(reader io.Reader, entry *zipDirectoryEntry) error {
	header := make([]byte, zipLocalHeaderBytes)
	if _, err := io.ReadFull(reader, header); err != nil {
		return a.failRead(err, fmt.Sprintf("the local header of entry %q is truncated", entry.name))
	}
	if !bytes.Equal(header[:4], []byte(zipLocalHeaderSignature)) {
		return fmt.Errorf("%w: entry %q does not start with a local-file header", ErrInvalidArchive, entry.name)
	}
	if entry.method != binary.LittleEndian.Uint16(header[8:10]) {
		return fmt.Errorf("%w: entry %q declares a different compression method in its local header", ErrInvalidArchive, entry.name)
	}

	flags := binary.LittleEndian.Uint16(header[6:8])
	if flags&zipEncryptedFlag != 0 {
		return fmt.Errorf("%w: entry %q is encrypted, so its content cannot be read as a package part", ErrInvalidArchive, entry.name)
	}

	nameLength := int(binary.LittleEndian.Uint16(header[26:28]))
	extraLength := int(binary.LittleEndian.Uint16(header[28:30]))
	if nameLength > zipMaxEntryNameBytes || extraLength > zipMaxEntryExtraBytes {
		return fmt.Errorf("%w: entry %q declares an unbounded name or metadata field", ErrInvalidArchive, entry.name)
	}

	name, err := readField(reader, nameLength)
	if err != nil {
		return a.failRead(err, fmt.Sprintf("the name of entry %q is truncated", entry.name))
	}
	if string(name) != entry.name {
		return fmt.Errorf("%w: local entry %q disagrees with directory entry %q", ErrInvalidArchive, name, entry.name)
	}
	// A local header may carry zero sizes when the entry ends with a data descriptor, so the directory sizes stay authoritative.
	if flags&zipDataDescriptorFlag == 0 {
		if declared := int64(binary.LittleEndian.Uint32(header[18:22])); declared != 0 && declared != entry.compressedSize {
			return fmt.Errorf("%w: entry %q declares a compressed size its directory record disagrees with", ErrInvalidArchive, entry.name)
		}
	}

	return a.failRead(skipBytes(reader, int64(extraLength)), fmt.Sprintf("the metadata of entry %q is truncated", entry.name))
}

// inflateEntry streams one entry's data into a bounded discard counter, or skips a stored one, and returns the inflated byte count.
func (a *archiveVerifier) inflateEntry(reader io.Reader, entry zipDirectoryEntry) (int64, error) {
	if entry.method == zipStoreMethod {
		if entry.compressedSize != entry.inflatedSize {
			return 0, fmt.Errorf("%w: entry %q is stored but declares different compressed and uncompressed sizes", ErrInvalidArchive, entry.name)
		}
		written, err := io.CopyN(io.Discard, reader, entry.compressedSize)
		if err != nil {
			return 0, a.failRead(err, fmt.Sprintf("the data of entry %q is truncated", entry.name))
		}

		return written, nil
	}

	inflater := &boundedInflater{limit: a.inflatedLimit}
	deflate := flate.NewReader(io.LimitReader(reader, entry.compressedSize))
	// The copy already reported a corrupt or oversized stream, so a close failure cannot change the verdict.
	defer func() { _ = deflate.Close() }()
	if _, err := io.Copy(inflater, deflate); err != nil {
		if errors.Is(err, ErrArchiveTooLarge) {
			return 0, fmt.Errorf("%w: entry %q inflates past %d bytes", ErrArchiveTooLarge, entry.name, a.inflatedLimit)
		}
		return 0, fmt.Errorf("%w: the data of entry %q is not a readable deflate stream: %s", ErrInvalidArchive, entry.name, err)
	}

	return inflater.total, nil
}

// hasContentTypesEntry reports whether the archive carries the package part every OOXML format must contain.
func hasContentTypesEntry(entries []zipDirectoryEntry) bool {
	for _, entry := range entries {
		if entry.name == contentTypesEntry {
			return true
		}
	}

	return false
}

// readField reads exactly n bytes, which a truncated archive fails to deliver.
func readField(reader io.Reader, n int) ([]byte, error) {
	if n == 0 {
		return nil, nil
	}

	field := make([]byte, n)
	if _, err := io.ReadFull(reader, field); err != nil {
		return nil, err
	}

	return field, nil
}

// skipBytes advances the reader past n bytes, reporting an archive truncated before them.
func skipBytes(reader io.Reader, n int64) error {
	if n == 0 {
		return nil
	}
	if _, err := io.CopyN(io.Discard, reader, n); err != nil {
		return err
	}

	return nil
}
