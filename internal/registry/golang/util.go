package golang

import (
	"errors"
	"fmt"
	"strings"

	"golang.org/x/mod/module"
	"golang.org/x/mod/semver"
)

var (
	ErrInvalidPath       = errors.New("invalid goproxy path")
	ErrUnsupportedAction = errors.New("unsupported action")
)

// ParsePath parses a goproxy path (e.g. <module>/@v/<version>.info or
// <module>/@latest) and returns the module path, version (if any), and
// extension/action (.info, .mod, .zip, list, or latest).
func ParsePath(path string) (modulePath, version, ext string, err error) {
	if mod, ok := strings.CutSuffix(path, "/@latest"); ok {
		if mod == "" || strings.Contains(mod, "/@v/") || strings.HasSuffix(mod, "/@v") {
			return "", "", "", ErrInvalidPath
		}
		return mod, "", "latest", nil
	}

	idx := strings.LastIndex(path, "/@v/")
	if idx == -1 {
		return "", "", "", ErrInvalidPath
	}

	modulePath = path[:idx]
	action := path[idx+4:]

	if action == "list" {
		return modulePath, "", "list", nil
	}

	if strings.HasSuffix(action, ".info") {
		return modulePath, strings.TrimSuffix(action, ".info"), ".info", nil
	}
	if strings.HasSuffix(action, ".mod") {
		return modulePath, strings.TrimSuffix(action, ".mod"), ".mod", nil
	}
	if strings.HasSuffix(action, ".zip") {
		return modulePath, strings.TrimSuffix(action, ".zip"), ".zip", nil
	}

	return modulePath, "", "", ErrUnsupportedAction
}

// validateUploadTarget checks that an escaped module path and version from an
// upload URL are ones the go command could request. Both become part of the
// storage key, so this also rejects names a filesystem could resolve to another
// module's file, such as "./" segments or uppercase letters not escaped as "!x".
func validateUploadTarget(escapedPath, escapedVersion string) error {
	path, err := module.UnescapePath(escapedPath)
	if err != nil {
		return err
	}
	version, err := module.UnescapeVersion(escapedVersion)
	if err != nil {
		return err
	}
	if module.CanonicalVersion(version) != version {
		return fmt.Errorf("version %q is not canonical", version)
	}
	return module.Check(path, version)
}

// isNewerLatest reports whether candidate should be preferred over best when
// selecting a module's @latest version. Release versions beat pre-releases
// (including pseudo-versions); otherwise the higher semver wins.
func isNewerLatest(candidate, best string) bool {
	if best == "" {
		return true
	}
	candPre := semver.Prerelease(candidate) != ""
	bestPre := semver.Prerelease(best) != ""
	if candPre != bestPre {
		return !candPre
	}
	return semver.Compare(candidate, best) > 0
}

// goBlobKey builds a storage key scoped to the module so that different
// modules sharing a version (e.g. two modules both at v0.3.0) don't collide
// on the same "<version>.<ext>" filename.
func goBlobKey(repoID uint, modulePath, filename string) string {
	return fmt.Sprintf("%d/%s/%s", repoID, modulePath, filename)
}
