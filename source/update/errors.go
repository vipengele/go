package update

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"syscall"
	"time"
	"unicode/utf8"
)

// maxErrorBody is the most response-body bytes a [StatusError] keeps.
const maxErrorBody = 1 << 10

// ErrPrerelease reports that the release a source marks as its latest is a pre-release, asked for
// on the [Stable] channel, which receives no pre-release.
var ErrPrerelease = errors.New("update: latest release is a pre-release")

// ErrNoRelease reports a source that holds no release the channel receives. A [Source] returns it,
// possibly wrapped, so a caller can tell "nothing published yet" from a failed lookup.
var ErrNoRelease = errors.New("update: no release the channel receives")

// ErrAssetsNotListed reports a release whose assets the source did not list, from a [Source] that
// cannot say where an asset of a given name is downloaded from: it is not an [AssetLocator].
var ErrAssetsNotListed = errors.New("update: release assets are not listed")

// ErrBackupInUse reports an update refused because [Config.BackupGuard] says the backup beside
// the executable is in use: installing would replace the backup an unsettled update still needs.
// [Config.Apply] and [Config.Install] return it, wrapped, before they change anything.
var ErrBackupInUse = errors.New("update: the backup of the previous binary is in use")

// StatusError reports a response with a non-success HTTP status.
type StatusError struct {
	// URL is the address that was requested.
	URL string
	// StatusCode is the HTTP status code of the response.
	StatusCode int
	// Body is the start of the response body, at most 1 KiB. It is empty when [Config.Download] was
	// redirected to the response, whose body can quote the signed URL that was requested.
	Body string
}

// newStatusError returns a [StatusError] whose Body is body cut to 1 KiB, on a character
// boundary so the result stays valid UTF-8 when body is.
func newStatusError(url string, statusCode int, body string) *StatusError {
	return &StatusError{URL: url, StatusCode: statusCode, Body: cutErrorBody(body)}
}

// cutErrorBody returns body cut to [maxErrorBody] bytes, on a character boundary so the result
// stays valid UTF-8 when body is. A body within the limit is returned as it is.
func cutErrorBody(body string) string {
	if len(body) <= maxErrorBody {
		return body
	}

	cut := maxErrorBody
	for cut > 0 && !utf8.RuneStart(body[cut]) {
		cut--
	}

	return body[:cut]
}

// Error implements error.
func (e *StatusError) Error() string {
	if e.Body == "" {
		return fmt.Sprintf("update: GET %s: unexpected status %d", e.URL, e.StatusCode)
	}

	return fmt.Sprintf("update: GET %s: unexpected status %d: %s", e.URL, e.StatusCode, e.Body)
}

// RateLimitError reports a GitHub API response that refused the request because a rate limit is
// exhausted: a 403 or 429 with X-RateLimit-Remaining of 0, or with a Retry-After.
type RateLimitError struct {
	// Reset is when the limit lifts; the zero time when the response did not say.
	Reset time.Time
	// Limit is the requests allowed per window, from X-RateLimit-Limit; 0 when absent.
	Limit int
	// Remaining is the requests left in the window, from X-RateLimit-Remaining; 0 when the limit
	// is exhausted or the header is absent.
	Remaining int
	// Authenticated is whether the request carried an Authorization header.
	Authenticated bool
	// Status is the response as a [*StatusError].
	Status *StatusError
}

// Error implements error.
func (e *RateLimitError) Error() string {
	msg := fmt.Sprintf("update: GET %s: GitHub API rate limit exceeded", e.Status.URL)
	if !e.Reset.IsZero() {
		msg += "; resets at " + e.Reset.UTC().Format(time.RFC3339)
	}

	if !e.Authenticated {
		msg += "; unauthenticated requests are limited to 60 per hour"
	}

	return msg
}

// Unwrap returns the response, so errors.As reaches the [*StatusError].
func (e *RateLimitError) Unwrap() error { return e.Status }

// TokenRejectedError reports a GitHub API 401 to a request that carried an Authorization header:
// the token is invalid, expired or revoked. The request is not retried without it.
type TokenRejectedError struct {
	// Status is the response as a [*StatusError].
	Status *StatusError
}

// Error implements error.
func (e *TokenRejectedError) Error() string {
	return fmt.Sprintf(
		"update: GET %s: GitHub rejected the token (status %d); check GH_TOKEN, GITHUB_TOKEN or Config.Token",
		e.Status.URL, e.Status.StatusCode,
	)
}

// Unwrap returns the response, so errors.As reaches the [*StatusError].
func (e *TokenRejectedError) Unwrap() error { return e.Status }

// TimeoutError reports a request whose deadline expired: the source's own timeout, a shorter
// deadline on the caller's context, or the HTTP client's timeout.
type TimeoutError struct {
	// URL is the address that was requested.
	URL string
	// Err is the underlying cause.
	Err error
}

// Error implements error.
func (e *TimeoutError) Error() string {
	return fmt.Sprintf("update: GET %s: timed out: %v", e.URL, e.Err)
}

// Unwrap returns the underlying cause, so errors.Is reaches [context.DeadlineExceeded] when the
// cause is a context deadline.
func (e *TimeoutError) Unwrap() error { return e.Err }

// Timeout reports true, satisfying [net.Error].
func (*TimeoutError) Timeout() bool { return true }

// Temporary reports true, satisfying [net.Error]: a timed-out request may succeed when retried.
func (*TimeoutError) Temporary() bool { return true }

var _ net.Error = (*TimeoutError)(nil)

// TagError reports a release tag that is not a plain release version, such as a malformed tag
// or a prefixed one like "source/update/v1.2.3".
type TagError struct {
	// Tag is the tag as the source published it.
	Tag string
	// Err is why the tag was rejected.
	Err error
}

// Error implements error.
func (e *TagError) Error() string {
	if e.Err == nil {
		return fmt.Sprintf("update: invalid release tag %q", e.Tag)
	}

	return fmt.Sprintf("update: invalid release tag %q: %v", e.Tag, e.Err)
}

// Unwrap returns the reason the tag was rejected.
func (e *TagError) Unwrap() error { return e.Err }

// AssetNotFoundError reports a release that does not list the asset a [Config] names for the
// platform.
type AssetNotFoundError struct {
	// Tag is the release's tag.
	Tag string
	// Name is the asset name that was expected.
	Name string
}

// Error implements error.
func (e *AssetNotFoundError) Error() string {
	return fmt.Sprintf("update: release %s has no asset %q", e.Tag, e.Name)
}

// ChecksumMismatchError reports a downloaded archive whose SHA-256 digest differs from the one the
// checksums file lists for it.
type ChecksumMismatchError struct {
	// Name is the archive's asset name.
	Name string
	// Want is the hex digest the checksums file lists.
	Want string
	// Got is the hex digest of the downloaded bytes.
	Got string
}

// Error implements error.
func (e *ChecksumMismatchError) Error() string {
	return fmt.Sprintf("update: checksum mismatch for %q: want %s, got %s", e.Name, e.Want, e.Got)
}

// ChecksumNotFoundError reports a checksums file with no entry for the archive.
type ChecksumNotFoundError struct {
	// Name is the archive's asset name.
	Name string
}

// Error implements error.
func (e *ChecksumNotFoundError) Error() string {
	return fmt.Sprintf("update: checksums file has no entry for %q", e.Name)
}

// ChecksumConflictError reports a checksums file that lists two different digests for the archive.
type ChecksumConflictError struct {
	// Name is the archive's asset name.
	Name string
}

// Error implements error.
func (e *ChecksumConflictError) Error() string {
	return fmt.Sprintf("update: checksums file lists conflicting digests for %q", e.Name)
}

// SignatureMalformedError reports a signature asset that is not a minisign signature file.
type SignatureMalformedError struct {
	// Name is the signature's asset name.
	Name string
	// Err says what is wrong with the file.
	Err error
}

// Error implements error.
func (e *SignatureMalformedError) Error() string {
	return fmt.Sprintf("update: signature %q does not parse: %v", e.Name, e.Err)
}

// Unwrap returns what is wrong with the file.
func (e *SignatureMalformedError) Unwrap() error { return e.Err }

// UnknownKeyError reports a signature made by a key that no entry of Config.TrustedKeys carries, as
// a tool that has not yet learnt of a key rotation sees it.
type UnknownKeyError struct {
	// Name is the signature's asset name.
	Name string
	// KeyID is the signature's key id as minisign prints it: 16 uppercase hexadecimal digits.
	KeyID string
}

// Error implements error.
func (e *UnknownKeyError) Error() string {
	return fmt.Sprintf("update: signature %q is made by key %s, which is not trusted", e.Name, e.KeyID)
}

// SignatureMismatchError reports a signature that does not verify over the checksums file with the
// trusted key its key id names: the checksums file, or the signature, is not the one the key's
// holder signed.
type SignatureMismatchError struct {
	// Name is the signature's asset name.
	Name string
	// KeyID is the key id of the signature and of the trusted key it was checked with, as minisign
	// prints it.
	KeyID string
	// Err says which of the signature's two parts failed.
	Err error
}

// Error implements error.
func (e *SignatureMismatchError) Error() string {
	return fmt.Sprintf("update: signature %q does not verify with key %s: %v", e.Name, e.KeyID, e.Err)
}

// Unwrap returns which of the signature's two parts failed.
func (e *SignatureMismatchError) Unwrap() error { return e.Err }

// SizeLimitError reports a download that exceeded its byte cap: the archive, the checksums file or
// its signature.
type SizeLimitError struct {
	// URL is the address that was downloaded.
	URL string
	// Limit is the most bytes the download may carry.
	Limit int64
}

// Error implements error.
func (e *SizeLimitError) Error() string {
	return fmt.Sprintf("update: GET %s: exceeds the limit of %d bytes", e.URL, e.Limit)
}

// ErrEmptyAsset reports a binary of zero bytes: a raw asset, or the entry an archive holds.
var ErrEmptyAsset = errors.New("update: binary is empty")

// ErrNotGzip reports a tar.gz archive whose bytes do not start with the gzip magic number.
var ErrNotGzip = errors.New("update: archive is not gzip-compressed")

// ErrTruncatedGzip reports a tar.gz archive cut short: a gzip stream that ends before its trailer,
// or a tar stream that ends early inside an intact gzip stream.
var ErrTruncatedGzip = errors.New("update: gzip stream is truncated")

// ExtractLimitError reports an extraction that exceeded its byte cap, [Config.MaxExtractBytes].
type ExtractLimitError struct {
	// Name is the entry the cap was reached in. For a tar.gz archive it is the entry whose header
	// was read last, empty when the cap is reached before the first header; for a zip archive, the
	// selected entry; for a raw asset, the binary's file name.
	Name string
	// Limit is the most bytes the extraction may read or write.
	Limit int64
}

// Error implements error.
func (e *ExtractLimitError) Error() string {
	return fmt.Sprintf("update: extracting %q: exceeds the limit of %d bytes", e.Name, e.Limit)
}

// UnsafeEntryError reports an archive entry that extraction refuses to read: a name that could
// reach outside the archive, such as an absolute path, a ".." component, a backslash, a drive
// letter or a NUL byte, or an entry that is not a regular file or a directory, such as a symbolic
// link, a hard link or a device.
type UnsafeEntryError struct {
	// Name is the entry's name as the archive records it.
	Name string
	// Reason says why the entry is refused.
	Reason string
	// Err is the underlying cause, when the archive reader reported one; nil otherwise.
	Err error
}

// Error implements error.
func (e *UnsafeEntryError) Error() string {
	return fmt.Sprintf("update: unsafe archive entry %q: %s", e.Name, e.Reason)
}

// Unwrap returns the underlying cause, so errors.Is reaches an error such as
// [archive/zip.ErrInsecurePath].
func (e *UnsafeEntryError) Unwrap() error { return e.Err }

// BinaryNotFoundError reports an archive that holds no regular file named like the binary.
type BinaryNotFoundError struct {
	// Name is the binary's file name that was looked for.
	Name string
}

// Error implements error.
func (e *BinaryNotFoundError) Error() string {
	return fmt.Sprintf("update: archive has no file named %q", e.Name)
}

// MultipleBinariesError reports an archive that holds more than one regular file named like the
// binary, so which one to stage is ambiguous.
type MultipleBinariesError struct {
	// Name is the binary's file name that was looked for.
	Name string
	// Entries are the names of the matching entries, in archive order.
	Entries []string
}

// Error implements error.
func (e *MultipleBinariesError) Error() string {
	return fmt.Sprintf("update: archive has %d files named %q: %q", len(e.Entries), e.Name, e.Entries)
}

// UnsupportedFormatError reports an archive format that [Config.Extract] has no extractor for.
type UnsupportedFormatError struct {
	// Ext is the AssetExt that names the format.
	Ext string
}

// Error implements error.
func (e *UnsupportedFormatError) Error() string {
	return fmt.Sprintf("update: no extractor for archive format %q", e.Ext)
}

// PermissionError reports a filesystem operation on the installed executable's path that the
// operating system refused for lack of permission, or because the file system is read-only there, as
// the sandbox of a service can make it.
type PermissionError struct {
	// Path is the file or directory the operation was refused on.
	Path string
	// Op names the operation that was refused, such as "create" or "rename".
	Op string
	// Hint is a sentence for the user on how to get write access, such as reinstalling into a
	// directory they own, rerunning with elevated privileges or making a read-only directory
	// writable in the service's sandbox.
	Hint string
	// Err is the underlying cause.
	Err error
}

// Error implements error.
func (e *PermissionError) Error() string {
	msg := fmt.Sprintf("update: %s %s", e.Op, e.Path)
	// Err itself says that the file system is read-only, which is no matter of permissions.
	if !errors.Is(e.Err, syscall.EROFS) {
		msg += ": permission denied"
	}

	if e.Err != nil {
		msg = fmt.Sprintf("%s: %v", msg, e.Err)
	}

	if e.Hint != "" {
		msg = fmt.Sprintf("%s (%s)", msg, e.Hint)
	}

	return msg
}

// Unwrap returns the underlying cause.
func (e *PermissionError) Unwrap() error { return e.Err }

// Is reports whether target is [fs.ErrPermission], so errors.Is matches whatever the underlying
// cause is.
func (*PermissionError) Is(target error) bool { return target == fs.ErrPermission }

// BackupLockedError reports a backup of the previous binary that could not be removed because
// another process holds it open, as a running executable is on Windows. The backup stays on disk
// and the update itself has succeeded.
type BackupLockedError struct {
	// Path is the backup file.
	Path string
	// Err is the underlying cause.
	Err error
}

// Error implements error.
func (e *BackupLockedError) Error() string {
	return fmt.Sprintf("update: backup %q is in use and was not removed: %v", e.Path, e.Err)
}

// Unwrap returns the underlying cause.
func (e *BackupLockedError) Unwrap() error { return e.Err }

// RestoreError reports an install whose rename of the new binary into place failed and whose
// restore of the previous binary failed too, so the executable's path may hold no binary.
type RestoreError struct {
	// Path is the executable's path.
	Path string
	// Backup is the file holding the previous binary, to be moved back to Path by hand.
	Backup string
	// Err is why the new binary could not be moved into place.
	Err error
	// RestoreErr is why the previous binary could not be moved back.
	RestoreErr error
}

// Error implements error.
func (e *RestoreError) Error() string {
	return fmt.Sprintf(
		"update: installing %q failed: %v; restoring the previous binary from %q failed: %v",
		e.Path, e.Err, e.Backup, e.RestoreErr,
	)
}

// Unwrap returns both causes, so errors.Is and errors.As reach either.
func (e *RestoreError) Unwrap() []error { return []error{e.Err, e.RestoreErr} }

// classifyError turns an error from a request to url into the error a caller sees. A cancellation
// is returned as it is, because it is the caller's own doing and not a timeout. An expired context
// deadline or a [net.Error] reporting Timeout becomes a [*TimeoutError]. Any other error,
// including a nil one, is returned unchanged.
func classifyError(url string, err error) error {
	if err == nil || errors.Is(err, context.Canceled) {
		return err
	}

	var timeout *TimeoutError
	if errors.As(err, &timeout) {
		return err
	}

	var netErr net.Error
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout()) {
		return &TimeoutError{URL: url, Err: err}
	}

	return err
}

// ManagedInstallError reports a running executable that an external manager owns, which an
// in-place update would fight with.
type ManagedInstallError struct {
	// Path is the path of the running executable.
	Path string
	// Resolved is Path with its symbolic links resolved; it equals Path when there are none or
	// they could not be resolved.
	Resolved string
	// Manager names what manages the install, such as "Homebrew".
	Manager string
	// Instead is a full clause saying what to do instead of updating the binary in place.
	Instead string
}

// Error implements error.
func (e *ManagedInstallError) Error() string {
	if e.Resolved == e.Path {
		return fmt.Sprintf("update: %s is managed by %s; %s", e.Path, e.Manager, e.Instead)
	}

	return fmt.Sprintf("update: %s (resolves to %s) is managed by %s; %s", e.Path, e.Resolved, e.Manager, e.Instead)
}

// DevBuildError reports a running program whose version is not a release version, which an update
// has nothing to compare against.
type DevBuildError struct {
	// Name is the tool's name.
	Name string
	// Version is the running version; empty when the build carries none.
	Version string
}

// Error implements error.
func (e *DevBuildError) Error() string {
	if e.Version == "" {
		return fmt.Sprintf("%s has no release version (a development build); install a release to update", e.Name)
	}

	return fmt.Sprintf("%s %s is a development build; install a release to update", e.Name, e.Version)
}

// DowngradeError reports a version below the downgrade floor: the higher of the highest version
// ever applied and the running version. [Config.CheckDowngrade] returns it.
type DowngradeError struct {
	// Name is the tool's name.
	Name string
	// Version is the refused version.
	Version string
	// Floor is the lowest version an update may install without being asked to downgrade.
	Floor string
}

// Error implements error.
func (e *DowngradeError) Error() string {
	return fmt.Sprintf(
		"%s %s is below %s, the highest version applied or running; a downgrade must be asked for explicitly",
		e.Name, e.Version, e.Floor,
	)
}

// PreflightError reports a staged binary that [Config.CheckStaged] refused: running it with
// "version --json" failed, timed out or printed an answer that is not the selected release for
// the Config's platform, or a [Preflight] hook vetoed it.
type PreflightError struct {
	// Path is the path of the staged binary.
	Path string
	// Reason says why the binary was refused, such as the version it reported against the tag
	// that was selected.
	Reason string
	// Stderr is the start of what the binary wrote to its standard error, at most 1 KiB, cut on a
	// character boundary; empty when it wrote nothing or did not run.
	Stderr string
	// Err is the underlying cause: the error running the binary, [context.DeadlineExceeded] when
	// PreflightTimeout expired, the error decoding its output, or the hook's error. It is nil when
	// the refusal has no cause beyond Reason.
	Err error
}

// Error implements error.
func (e *PreflightError) Error() string {
	msg := fmt.Sprintf("update: preflight of %s: %s", e.Path, e.Reason)
	if e.Err != nil {
		msg = fmt.Sprintf("%s: %v", msg, e.Err)
	}

	if e.Stderr != "" {
		msg = fmt.Sprintf("%s; stderr: %s", msg, e.Stderr)
	}

	return msg
}

// Unwrap returns the underlying cause.
func (e *PreflightError) Unwrap() error { return e.Err }
