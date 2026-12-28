package update

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"go.vipengele.org/cli/spec"
	"go.vipengele.org/cli/spec/paths"
	"go.vipengele.org/cli/spec/terminal"
	"go.vipengele.org/commons/validate"
	"go.vipengele.org/filelock"
	"go.vipengele.org/update/asset"
	"go.vipengele.org/update/internal/minisign"
)

// optOutSuffix is the suffix of the environment variable that turns update checks off. The
// variable's full name is Identity.EnvVar(optOutSuffix): "ATK_NO_UPDATE_CHECK" for EnvPrefix
// "ATK".
const optOutSuffix = "NO_UPDATE_CHECK"

// tempPrefixSuffix follows the binary name in the default [Config.TempPrefix].
const tempPrefixSuffix = "-update-"

const (
	// defaultMaxDownloadBytes is the [Config.MaxDownloadBytes] a zero value resolves to.
	defaultMaxDownloadBytes int64 = 256 << 20
	// defaultMaxExtractBytes is the [Config.MaxExtractBytes] a zero value resolves to.
	defaultMaxExtractBytes int64 = 512 << 20
	// defaultDownloadTimeout is the [Config.DownloadTimeout] a zero value resolves to.
	defaultDownloadTimeout = 5 * time.Minute
	// defaultPreflightTimeout is the [Config.PreflightTimeout] a zero value resolves to.
	defaultPreflightTimeout = 10 * time.Second
	// defaultCheckInterval is the [Config.CheckInterval] a zero value resolves to.
	defaultCheckInterval = 24 * time.Hour
	// minCheckInterval is the shortest [Config.CheckInterval] that is valid.
	minCheckInterval = time.Hour
	// defaultCheckWait is the [Config.CheckWait] a zero value resolves to.
	defaultCheckWait = 250 * time.Millisecond
	// maxCheckWait is the longest [Config.CheckWait] that is valid.
	maxCheckWait = 2 * time.Second
)

// lockFileName is the name, in the StateDir, of the file the default [Config.Locker] locks.
const lockFileName = "update.lock"

// Config is everything the update library needs to know about a tool, and every seam through
// which it reaches the outside world. Any field left at its zero value takes its production
// default, documented on the field. The embedded [spec.Identity] is required in full.
//
// A Config must also state its signature policy: TrustedKeys, or AllowUnsigned. A Config with
// neither, including the zero Config, is invalid for every operation, Check and CheckManaged
// included, because each resolves the Config and so validates it. A Config with both is invalid
// too.
//
// Config holds func fields, so it is not comparable.
type Config struct {
	spec.Identity

	// BinaryName is the name of the tool's binary. Empty means Identity.Name.
	BinaryName string
	// TempPrefix prefixes the names of the temporary files an update writes. Empty means
	// BinaryName followed by "-update-".
	TempPrefix string
	// TempDir is the directory the temporary files of an update are created in. Empty means
	// [os.TempDir].
	TempDir string
	// MaxDownloadBytes is the most bytes a single download may read. Zero means 256 MiB; a negative
	// value is invalid.
	MaxDownloadBytes int64
	// MaxExtractBytes is the most bytes extracting a single archive may write. Zero means 512 MiB; a
	// negative value is invalid.
	MaxExtractBytes int64
	// DownloadTimeout bounds the whole of a single download. Zero means 5 minutes; a negative value
	// is invalid.
	DownloadTimeout time.Duration
	// PreflightTimeout bounds the run of the staged binary's "version --json" by
	// [Config.CheckStaged]; the binary is killed when it expires. Zero means 10 seconds; a negative
	// value is invalid.
	PreflightTimeout time.Duration
	// AssetTemplate names the release asset that holds the binary for a platform, written in the
	// template language of package asset: {name}, {version}, {tag}, {os}, {arch} and {ext}. Empty
	// means [asset.DefaultTemplate].
	AssetTemplate string
	// AssetExt is the archive extension {ext} stands for, without a leading ".", and it decides the
	// archive format: "tar.gz" or "tgz" is a gzip-compressed tar, "zip" a zip, matched exactly in
	// lower case. Empty means [asset.DefaultExtFor] the resolved GOOS: "zip" for "windows",
	// "tar.gz" for every other GOOS; a non-empty AssetExt is used on every GOOS. An AssetTemplate
	// without {ext} names a raw binary and ignores AssetExt. It carries no other per-OS rules: a
	// tool whose assets differ by platform writes the difference into AssetTemplate, and a
	// raw-binary tool leaves {ext} out of it.
	AssetExt string
	// ChecksumsAsset is the name of the release asset that lists every asset's checksum, written
	// in the template language of package asset: it takes every placeholder but {ext}. Empty means
	// [asset.DefaultChecksumsTemplate].
	ChecksumsAsset string
	// TrustedKeys are the minisign public keys a release's checksums file may be signed by. Each
	// entry is the base64 key line of a minisign.pub, optionally preceded by its "untrusted
	// comment:" line, so an embedded minisign.pub works as is. Several keys may be listed, for a
	// rotation; a signature by any one of them is accepted. Keys come from here alone. It is
	// required unless AllowUnsigned is set, and the two are mutually exclusive.
	TrustedKeys []string
	// AllowUnsigned states that the tool's releases carry no signature, so no signature is fetched
	// and the checksum is the only check. It is required unless TrustedKeys is non-empty, and the
	// two are mutually exclusive.
	AllowUnsigned bool
	// Channel is the channel whose releases the update selects: a channel receives every release
	// whose own channel is at or below it. The zero value is [Stable]. A tool maps its own
	// config-file key onto it through [ParseChannel]; a value outside Stable, Beta and Edge is
	// invalid.
	Channel Channel
	// StateDir is the directory the library keeps its state in. Empty means the state directory
	// [paths.Resolve] resolves for the Identity, through the GOOS, Getenv and UserHomeDir seams: on
	// Linux $XDG_STATE_HOME/<DirName> or ~/.local/state/<DirName>, and <PREFIX>_HOME/state when
	// that variable is set. Only the state directory is resolved, so the home directory is needed
	// only when the state directory itself falls back to it. An explicit StateDir is used as given.
	//
	// A process running as root on Unix creates, writes and reads nothing in StateDir unless root
	// owns it and every directory above it; those that do not exist are passed over. Files root left
	// in a user's directory, as an update run with sudo -E would, are ones the user cannot read, and
	// files root read there would be ones the user can write. Such a run still updates, but it caches
	// no response, only the running Version is the floor of [Config.CheckDowngrade], its
	// HighestApplied is not recorded and its background check announces no release.
	//
	// A tool that runs as root over such a directory and sets one of StateStore and Locker sets both:
	// the default Locker fails before a StateStore is reached, and the default store records no
	// attempt, so every check would query the Source.
	//
	// Owners alone are looked at, not permissions, and a symbolic link counts as the directory it
	// leads to, whose own parents are not looked at: whoever sets StateDir for root keeps every other
	// account from writing there.
	StateDir string
	// PathsLayout is the directory layout the default StateDir is resolved under, forwarded to
	// [paths.Options].Layout. The zero value, [paths.LayoutDefault], chooses the layout from GOOS;
	// another value applies on every GOOS, so [paths.LayoutXDG] on "darwin" resolves under
	// $XDG_STATE_HOME. It does not change the asset extension, the ".exe" binary name or container
	// detection, which GOOS alone decides. A value that is not [paths.Layout.Valid] is invalid.
	PathsLayout paths.Layout
	// Source reports the releases the tool can update to. Nil means the [GitHubSource] for the
	// Identity's Owner and Repo, making its requests through HTTPClient, authenticating with Token
	// and keeping its REST API responses in the file "github-cache.json" in the resolved StateDir
	// ([NewFileResponseCache]). A supplied Source is used as given.
	Source Source
	// PostUpdate lists the hooks [RunPostUpdate] runs, in order, once the installed binary has
	// replaced the old one. Empty means none.
	PostUpdate []PostUpdate
	// Preflight lists the tool's own checks of a staged binary, which [Config.CheckStaged] runs in
	// order once the binary has answered "version --json" as the selected release for the
	// platform. The first hook to return an error vetoes the install and the later hooks do not
	// run. The binary may still be refused after a hook passes, so a hook is side-effect-free or
	// cleans up after itself. Empty means none.
	Preflight []Preflight
	// Version is the running program's version. A version that is not a release version, as
	// version.IsRelease in go.vipengele.org/cli/spec/version defines it (empty, "dev", a
	// pseudo-version, or any version with build metadata such as "+dirty"), never checks for an
	// update. The zero value is empty, so a Config that sets no Version never checks.
	Version string
	// DisableCheck turns the background update check off when true. The zero value leaves it on.
	DisableCheck bool
	// CheckInterval is the minimum time between check attempts. Zero means 24 hours; a negative
	// value or one under 1 hour is invalid.
	CheckInterval time.Duration
	// StateStore keeps the state of the update check between runs. Nil means a store of the file
	// "update-state.json" in the resolved StateDir, whose Save fails and whose Load is the
	// zero State where StateDir says root writes and reads nothing.
	StateStore StateStore
	// CheckWait is the longest the background check may delay the command's exit. Zero means 250
	// milliseconds; a negative value or one over 2 seconds is invalid.
	CheckWait time.Duration
	// Locker serialises the check across processes. Nil means a lock on the file "update.lock" in
	// the resolved StateDir, which is created when it does not exist; taking it fails where StateDir
	// says root writes nothing.
	Locker filelock.Locker

	// HTTPClient makes every HTTP request. Nil means a new [http.Client] of the Config's own,
	// never [http.DefaultClient].
	HTTPClient *http.Client
	// Token returns the GitHub token the default Source authenticates its REST API requests with.
	// Nil means GH_TOKEN, or GITHUB_TOKEN when GH_TOKEN is empty, both read through Getenv. A
	// provider that returns "" opts out: the requests carry no Authorization header. An error fails
	// the API request, wrapped. A supplied Source ignores Token, and downloads never send it.
	Token func(ctx context.Context) (string, error)
	// Now returns the current time. Nil means [time.Now].
	Now func() time.Time
	// GOOS is the target operating system. Empty means [runtime.GOOS]. It also selects the
	// directory layout the default StateDir is resolved for, unless PathsLayout names one.
	GOOS string
	// GOARCH is the target architecture. Empty means [runtime.GOARCH].
	GOARCH string
	// Executable returns the path of the running binary. Nil means [os.Executable].
	Executable func() (string, error)
	// Getenv reads an environment variable. Nil means [os.Getenv]. The directory resolver reads
	// the environment through it too, and counts a variable whose value is "" as unset.
	Getenv func(string) string
	// UserHomeDir returns the user's home directory. Nil means [os.UserHomeDir]. It is consulted
	// only to resolve a default StateDir, and only when the layout's state directory falls back to
	// the home directory: never when <PREFIX>_HOME is set, on Linux when XDG_STATE_HOME is an
	// absolute path, or on Windows when LocalAppData is set.
	UserHomeDir func() (string, error)
	// EvalSymlinks returns a path with every symbolic link in it resolved. Nil means
	// [filepath.EvalSymlinks]. It resolves the path Executable returns before the path is matched
	// against the detectors of externally managed installs.
	EvalSymlinks func(string) (string, error)
	// Detectors are the tool's own detectors of externally managed installs, consulted in order
	// after the built-in ones. Nil means the built-in detectors alone; a nil entry is invalid.
	Detectors []Detector
	// InContainer reports whether the process runs inside a container. Nil means
	// [paths.InContainerFor] the Identity: the <EnvPrefix>_CONTAINER override when set, else the
	// [paths.InContainer] heuristic for the resolved GOOS, reading the environment through Getenv
	// and the real filesystem.
	InContainer func() bool
	// IsTerminal reports whether stderr is a terminal. Nil means the real standard streams, as
	// [terminal.Detect] probes them.
	IsTerminal func() bool
	// BackupGuard says whether the backup beside the executable is still needed. Nil means it
	// never is: [Config.RemoveStaleBackup] removes whatever backup is there, and [Config.Apply] and
	// [Config.Install] replace it.
	BackupGuard BackupGuard
}

// BackupGuard reports whether the backup [Config.Install] keeps beside the executable, the path
// of [Config.Target] followed by ".old", must stay because something still depends on it, such as
// a rollback of an update whose new build is not yet confirmed. A state machine holding the
// record of such an update implements it by reporting true while the record is pending.
//
// While BackupInUse reports true, [Config.RemoveStaleBackup] keeps the backup, and [Config.Apply]
// and [Config.Install] refuse with [ErrBackupInUse]: Apply before it makes any request, and
// Install again immediately before its first rename, so an update another process applies in the
// meantime leaves only the window between that check and the rename. When BackupInUse fails, each
// of them keeps the backup and returns its error, wrapped. BackupInUse may be called from any
// goroutine and must not block past ctx.
type BackupGuard interface {
	BackupInUse(ctx context.Context) (bool, error)
}

// Validate returns nil when the Config can be used. Otherwise it returns one error listing every
// problem at once: each [validate.FieldError] of [spec.Identity.Validate], which wraps
// [validate.ErrEmpty] or [validate.ErrInvalid]. Every other field is optional, and a non-empty
// AssetTemplate, ChecksumsAsset or AssetExt must be valid: AssetTemplate by [asset.Validate],
// ChecksumsAsset by [asset.ValidateChecksums], and AssetExt holding none of "/", "\", "{" and
// "}" and not starting with ".", and, when the AssetTemplate holds {ext}, being "tar.gz", "tgz" or
// "zip". MaxDownloadBytes, MaxExtractBytes, DownloadTimeout and PreflightTimeout must not be negative, no entry of
// Detectors may be nil, CheckInterval must be zero or at least 1 hour, and CheckWait must be
// between zero and 2 seconds. Each of those is a [validate.FieldError] wrapping
// [validate.ErrInvalid], the one for a nil detector naming its index as Detectors[i], and the
// AssetTemplate and ChecksumsAsset ones also wrap the error of package asset.
//
// The signature policy is checked too, each problem a [validate.FieldError] wrapping
// [validate.ErrInvalid]: an entry of TrustedKeys that does not parse, naming it as TrustedKeys[i]
// and wrapping the minisign error; an entry whose key id repeats an earlier one; TrustedKeys empty
// with AllowUnsigned false; and both set.
//
// A Channel outside [Stable], [Beta] and [Edge] is a [validate.FieldError] wrapping
// [validate.ErrInvalid].
func (c Config) Validate() error {
	return validate.Join(
		c.Identity.Validate(),
		checkTemplate("AssetTemplate", c.AssetTemplate, asset.Validate),
		checkTemplate("ChecksumsAsset", c.ChecksumsAsset, asset.ValidateChecksums),
		checkAssetExt(c.AssetTemplate, c.AssetExt, c.GOOS),
		checkNotNegative("MaxDownloadBytes", c.MaxDownloadBytes),
		checkNotNegative("MaxExtractBytes", c.MaxExtractBytes),
		checkNotNegative("DownloadTimeout", int64(c.DownloadTimeout)),
		checkNotNegative("PreflightTimeout", int64(c.PreflightTimeout)),
		checkDetectors(c.Detectors),
		checkSignaturePolicy(c.TrustedKeys, c.AllowUnsigned),
		checkChannel(c.Channel),
		checkPathsLayout(c.PathsLayout),
		checkInterval("CheckInterval", c.CheckInterval),
		checkWait(c.CheckWait),
	)
}

// checkChannel rejects a channel that is none of Stable, Beta and Edge.
func checkChannel(ch Channel) error {
	if !ch.valid() {
		return &validate.FieldError{
			Field: "Channel",
			Value: strconv.Itoa(int(ch)),
			Err:   fmt.Errorf("%w: must be Stable, Beta or Edge", validate.ErrInvalid),
		}
	}
	return nil
}

// checkPathsLayout rejects a layout that is not [paths.Layout.Valid].
func checkPathsLayout(l paths.Layout) error {
	if !l.Valid() {
		return &validate.FieldError{
			Field: "PathsLayout",
			Value: l.String(),
			Err:   fmt.Errorf("%w: must be a defined paths.Layout", validate.ErrInvalid),
		}
	}
	return nil
}

// checkWait rejects a wait that is negative or over [maxCheckWait]; zero means the default.
func checkWait(d time.Duration) error {
	if d < 0 || d > maxCheckWait {
		return &validate.FieldError{
			Field: "CheckWait",
			Value: d.String(),
			Err:   fmt.Errorf("%w: must be between zero and %v", validate.ErrInvalid, maxCheckWait),
		}
	}
	return nil
}

// dirLocker locks the file "update.lock" in dir, creating dir first: filelock refuses a missing
// directory, and nothing else creates the StateDir before the first save.
type dirLocker struct {
	dir string
}

// Lock creates the directory at 0700 and takes the lock under ctx.
func (l dirLocker) Lock(ctx context.Context) (func(), error) {
	locker, err := l.locker()
	if err != nil {
		return nil, err
	}
	return locker.Lock(ctx)
}

// TryLock creates the directory at 0700 and makes one attempt at the lock. The error wraps
// [filelock.ErrLocked] when another descriptor holds it.
func (l dirLocker) TryLock() (func(), error) {
	locker, err := l.locker()
	if err != nil {
		return nil, err
	}
	return locker.TryLock()
}

// locker creates the directory at 0700 and returns the Locker on the lock file in it.
func (l dirLocker) locker() (filelock.Locker, error) {
	if err := makeStateDir(l.dir); err != nil {
		return nil, fmt.Errorf("update: creating %s: %w", l.dir, err)
	}
	return filelock.New(filepath.Join(l.dir, lockFileName)), nil
}

// checkDetectors rejects every nil entry of detectors; a nil slice means the built-ins alone.
func checkDetectors(detectors []Detector) error {
	var errs []error
	for i, d := range detectors {
		if d == nil {
			errs = append(errs, &validate.FieldError{
				Field: "Detectors[" + strconv.Itoa(i) + "]",
				Value: "nil",
				Err:   fmt.Errorf("%w: must not be nil", validate.ErrInvalid),
			})
		}
	}
	return validate.Join(errs...)
}

// checkSignaturePolicy requires exactly one of keys and allowUnsigned, and every key to parse
// under an id no earlier key has.
func checkSignaturePolicy(keys []string, allowUnsigned bool) error {
	var errs []error
	seen := make(map[minisign.KeyID]int, len(keys))
	for i, entry := range keys {
		field := "TrustedKeys[" + strconv.Itoa(i) + "]"
		key, err := minisign.ParsePublicKey(entry)
		if err != nil {
			errs = append(errs, &validate.FieldError{Field: field, Value: entry, Err: fmt.Errorf("%w: %w", validate.ErrInvalid, err)})
			continue
		}
		if first, dup := seen[key.ID]; dup {
			errs = append(errs, &validate.FieldError{
				Field: field,
				Value: key.ID.String(),
				Err:   fmt.Errorf("%w: key id repeats TrustedKeys[%d]", validate.ErrInvalid, first),
			})
			continue
		}
		seen[key.ID] = i
	}
	switch {
	case len(keys) == 0 && !allowUnsigned:
		errs = append(errs, &validate.FieldError{
			Field: "TrustedKeys",
			Value: "[]",
			Err:   fmt.Errorf("%w: set TrustedKeys, or AllowUnsigned for a tool whose releases are unsigned", validate.ErrInvalid),
		})
	case len(keys) > 0 && allowUnsigned:
		errs = append(errs, &validate.FieldError{
			Field: "AllowUnsigned",
			Value: "true",
			Err:   fmt.Errorf("%w: must not be set together with TrustedKeys", validate.ErrInvalid),
		})
	}
	return validate.Join(errs...)
}

// lookupEnvOf adapts getenv to the LookupEnv of package paths, which counts a variable set to ""
// as unset.
func lookupEnvOf(getenv func(string) string) func(string) (string, bool) {
	return func(key string) (string, bool) {
		v := getenv(key)
		return v, v != "" // [lydite:exclude_from_mutation][paths counts a variable set to "" as unset and reads only the value, so the flag is unobservable]
	}
}

// checkNotNegative rejects a negative limit; zero means the default.
func checkNotNegative(field string, v int64) error {
	if v < 0 {
		return &validate.FieldError{Field: field, Value: strconv.FormatInt(v, 10), Err: fmt.Errorf("%w: must not be negative", validate.ErrInvalid)}
	}
	return nil
}

// checkInterval rejects an interval that is negative or under [minCheckInterval]; zero means the
// default.
func checkInterval(field string, d time.Duration) error {
	if d != 0 && d < minCheckInterval {
		return &validate.FieldError{
			Field: field,
			Value: d.String(),
			Err:   fmt.Errorf("%w: must be zero or at least %v", validate.ErrInvalid, minCheckInterval),
		}
	}
	return nil
}

// checkTemplate applies check to a non-empty template; an empty one means the default.
func checkTemplate(field, tmpl string, check func(string) error) error {
	if tmpl == "" {
		return nil
	}
	if err := check(tmpl); err != nil {
		return &validate.FieldError{Field: field, Value: tmpl, Err: fmt.Errorf("%w: %w", validate.ErrInvalid, err)}
	}
	return nil
}

// assetFormat is the layout of a release asset.
type assetFormat int

const (
	// formatRaw is a binary published as is.
	formatRaw assetFormat = iota + 1
	// formatTarGz is a gzip-compressed tar archive.
	formatTarGz
	// formatZip is a zip archive.
	formatZip
)

// deriveFormat returns the format of the asset an AssetTemplate and an AssetExt name for the target
// operating system goos, with an empty one standing for its default: an empty goos is
// [runtime.GOOS], and an empty ext is [asset.DefaultExtFor] goos. A template without {ext} is raw
// whatever the extension. Otherwise the extension decides, matched exactly; ok is false for one
// that names no supported format.
func deriveFormat(tmpl, ext, goos string) (f assetFormat, ok bool) {
	if tmpl == "" {
		tmpl = asset.DefaultTemplate
	}
	if !asset.UsesExt(tmpl) {
		return formatRaw, true
	}
	if ext == "" {
		if goos == "" {
			goos = runtime.GOOS
		}
		ext = asset.DefaultExtFor(goos)
	}
	switch ext {
	case "tar.gz", "tgz":
		return formatTarGz, true
	case "zip":
		return formatZip, true
	default:
		return 0, false
	}
}

// format returns the format of the asset c names. It reads the fields as given, so it is meant for
// a Config [Config.resolve] returned, which has passed [Config.Validate]: any extension a
// validated Config carries names a format.
func (c Config) format() assetFormat {
	f, _ := deriveFormat(c.AssetTemplate, c.AssetExt, c.GOOS)
	return f
}

// checkAssetExt rejects an extension that would change the asset name's structure: a path
// separator, a brace that could open a placeholder, or a leading "." the template already writes.
// It also rejects an extension that names no supported format when the template, which an empty
// value defaults, holds {ext}; an empty ext stands for the default for goos.
func checkAssetExt(tmpl, ext, goos string) error {
	if strings.ContainsAny(ext, `/\{}`) || strings.HasPrefix(ext, ".") {
		return &validate.FieldError{
			Field: "AssetExt",
			Value: ext,
			Err:   fmt.Errorf("%w: must not contain '/', '\\', '{' or '}' or start with '.'", validate.ErrInvalid),
		}
	}
	if _, ok := deriveFormat(tmpl, ext, goos); !ok {
		return &validate.FieldError{
			Field: "AssetExt",
			Value: ext,
			Err:   fmt.Errorf("%w: must be \"tar.gz\", \"tgz\" or \"zip\" when AssetTemplate holds {ext}", validate.ErrInvalid),
		}
	}
	return nil
}

// Resolved validates c and returns a copy with every zero field set to its production default.
// It never modifies c, and returns the zero Config with the error when c is invalid.
func (c Config) Resolved() (Config, error) {
	return c.resolve()
}

// resolve validates c and returns a copy with every zero field set to its production default.
// It never modifies c. An empty StateDir is the state directory [paths.Resolve] resolves, for the
// [paths.State] kind alone, for the Identity with the resolved GOOS, PathsLayout, Getenv and
// UserHomeDir, so a substituted seam decides it too; resolve fails when StateDir is empty and the state directory
// needs a home directory the resolver cannot find.
// An explicit StateDir is kept without consulting the resolver. A nil InContainer is likewise
// built over the resolved GOOS and Getenv, and a nil Token reads the environment through the
// resolved Getenv. A nil Source is built after StateDir is resolved, since its response cache
// lives there.
func (c Config) resolve() (Config, error) {
	if err := c.Validate(); err != nil {
		return Config{}, err
	}
	r := c
	if r.BinaryName == "" {
		r.BinaryName = r.Name
	}
	if r.TempPrefix == "" {
		r.TempPrefix = r.BinaryName + tempPrefixSuffix
	}
	if r.TempDir == "" {
		r.TempDir = os.TempDir()
	}
	if r.MaxDownloadBytes == 0 {
		r.MaxDownloadBytes = defaultMaxDownloadBytes
	}
	if r.MaxExtractBytes == 0 {
		r.MaxExtractBytes = defaultMaxExtractBytes
	}
	if r.DownloadTimeout == 0 {
		r.DownloadTimeout = defaultDownloadTimeout
	}
	if r.PreflightTimeout == 0 {
		r.PreflightTimeout = defaultPreflightTimeout
	}
	if r.AssetTemplate == "" {
		r.AssetTemplate = asset.DefaultTemplate
	}
	if r.ChecksumsAsset == "" {
		r.ChecksumsAsset = asset.DefaultChecksumsTemplate
	}
	if r.HTTPClient == nil {
		r.HTTPClient = &http.Client{}
	}
	if r.Now == nil {
		r.Now = time.Now
	}
	if r.GOOS == "" {
		r.GOOS = runtime.GOOS
	}
	if r.AssetExt == "" {
		r.AssetExt = asset.DefaultExtFor(r.GOOS)
	}
	if r.GOARCH == "" {
		r.GOARCH = runtime.GOARCH
	}
	if r.Executable == nil {
		r.Executable = os.Executable
	}
	if r.Getenv == nil {
		r.Getenv = os.Getenv
	}
	if r.Token == nil {
		r.Token = tokenFromEnv(r.Getenv)
	}
	if r.UserHomeDir == nil {
		r.UserHomeDir = os.UserHomeDir
	}
	if r.StateDir == "" {
		dirs, err := paths.Resolve(r.Identity, paths.Options{
			GOOS:        r.GOOS,
			Layout:      r.PathsLayout,
			LookupEnv:   lookupEnvOf(r.Getenv),
			UserHomeDir: r.UserHomeDir,
		}, paths.State)
		if err != nil {
			return Config{}, fmt.Errorf("update: resolving StateDir: %w", err)
		}
		r.StateDir = dirs.State()
	}
	if r.Source == nil {
		gh := NewGitHubSource(r.Identity, r.HTTPClient)
		gh.Now = r.Now
		gh.Token = r.Token
		gh.Cache = NewFileResponseCache(r.StateDir)
		r.Source = gh
	}
	if r.EvalSymlinks == nil {
		r.EvalSymlinks = filepath.EvalSymlinks
	}
	if r.InContainer == nil {
		probes := paths.Probes{GOOS: r.GOOS, LookupEnv: lookupEnvOf(r.Getenv)}
		r.InContainer = func() bool { return paths.InContainerFor(r.Identity, probes) }
	}
	if r.CheckInterval == 0 {
		r.CheckInterval = defaultCheckInterval
	}
	if r.CheckWait == 0 {
		r.CheckWait = defaultCheckWait
	}
	if r.Locker == nil {
		r.Locker = dirLocker{dir: r.StateDir}
	}
	if r.IsTerminal == nil {
		isTerminal := terminal.Detect(os.Stdin, os.Stdout, os.Stderr)
		r.IsTerminal = func() bool { return isTerminal(spec.Stderr) }
	}
	if r.StateStore == nil {
		r.StateStore = &fileStore{dir: r.StateDir}
	}
	return r, nil
}
