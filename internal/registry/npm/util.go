package npm

import (
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strings"

	"github.com/go-chi/chi/v5"
)

var (
	// publishableNameRegex matches the names npm accepts for new packages:
	// lowercase and URL-safe, with an optional scope.
	publishableNameRegex = regexp.MustCompile(`^(@[a-z0-9~-][a-z0-9._~-]*/)?[a-z0-9~-][a-z0-9._~-]*$`)
	semverRegex          = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?(\+[0-9A-Za-z.-]+)?$`)
)

// validatePublish checks that a publish payload targets the package in the
// request URL and that every attachment is named "<name>-<version>.tgz" for a
// version in the payload. Attachment names become storage keys, and a
// filesystem can resolve different names (such as "./a.tgz" and "a.tgz", or
// names differing only in case) to the same file.
func validatePublish(req *http.Request, payload *PublishPayload) error {
	if getPackageName(req) != payload.Name {
		return errors.New("package name does not match request URL")
	}
	if !isValidPackageName(payload.Name) || !publishableNameRegex.MatchString(payload.Name) {
		return errors.New("invalid package name")
	}
	if len(payload.Attachments) == 0 {
		return errors.New("publish payload has no attachments")
	}

	allowed := make(map[string]bool, len(payload.Versions))
	for version := range payload.Versions {
		if !semverRegex.MatchString(version) {
			return errors.New("invalid package version")
		}
		allowed[payload.Name+"-"+version+".tgz"] = true
	}
	for filename := range payload.Attachments {
		if !allowed[filename] {
			return errors.New("attachment name does not match package name and version")
		}
	}
	return nil
}

func isValidPackageName(pkgName string) bool {
	if pkgName == "" || strings.ContainsAny(pkgName, `\?#% `) || strings.Contains(pkgName, "..") {
		return false
	}
	parts := strings.Split(pkgName, "/")
	switch len(parts) {
	case 1:
		return parts[0] != "" && parts[0] != "." && !strings.HasPrefix(parts[0], "@")
	case 2:
		return strings.HasPrefix(parts[0], "@") && len(parts[0]) > 1 && parts[1] != "" && parts[1] != "."
	default:
		return false
	}
}

func resolveUpstreamURL(baseRaw, targetRaw string) (string, error) {
	if targetRaw == "" {
		return "", errors.New("empty upstream url")
	}
	parsed, err := url.Parse(targetRaw)
	if err != nil {
		return "", err
	}
	if !parsed.IsAbs() {
		base, err := url.Parse(baseRaw)
		if err != nil {
			return "", err
		}
		parsed = base.ResolveReference(parsed)
	}
	if (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return "", errors.New("invalid upstream url scheme or host")
	}
	return parsed.String(), nil
}

// getPackageName returns the package named in the request URL, or an empty
// string if it is not validly encoded. npm requests metadata for scoped packages
// with an encoded slash (/@scope%2fname) and tarballs with a plain one.
func getPackageName(req *http.Request) string {
	scope := chi.URLParam(req, "scope")
	pkg := chi.URLParam(req, "package")
	if scope != "" {
		pkg = fmt.Sprintf("@%s/%s", scope, pkg)
	}
	name, err := url.PathUnescape(pkg)
	if err != nil {
		return ""
	}
	return name
}

// storedFilename returns the name a tarball is recorded under. npm publishes
// scoped tarballs as "@scope/name-1.0.0.tgz" but downloads "name-1.0.0.tgz".
func storedFilename(pkgName, filename string) string {
	if scope, _, scoped := strings.Cut(pkgName, "/"); scoped {
		return scope + "/" + path.Base(filename)
	}
	return filename
}

func extractVersion(filename, pkgName string) string {
	base := path.Base(filename)
	if strings.HasSuffix(base, ".tgz") {
		base = strings.TrimSuffix(base, ".tgz")
	} else {
		return "unknown"
	}

	parts := strings.Split(pkgName, "/")
	shortName := parts[len(parts)-1]

	prefix := shortName + "-"
	if strings.HasPrefix(base, prefix) {
		return strings.TrimPrefix(base, prefix)
	}

	return "unknown"
}

// mergeMetadata merges additional NPM metadata into the base metadata.
// It prioritizes existing keys in base (so additional does not overwrite base).
func mergeMetadata(base, additional map[string]interface{}) map[string]interface{} {
	if base == nil {
		return additional
	}
	if additional == nil {
		return base
	}

	// Merge versions
	if addVersions, ok := additional["versions"].(map[string]interface{}); ok {
		if baseVersions, ok := base["versions"].(map[string]interface{}); ok {
			for k, v := range addVersions {
				if _, exists := baseVersions[k]; !exists {
					baseVersions[k] = v
				}
			}
		} else {
			base["versions"] = addVersions
		}
	}

	// Merge dist-tags
	if addTags, ok := additional["dist-tags"].(map[string]interface{}); ok {
		if baseTags, ok := base["dist-tags"].(map[string]interface{}); ok {
			for k, v := range addTags {
				if _, exists := baseTags[k]; !exists {
					baseTags[k] = v
				}
			}
		} else {
			base["dist-tags"] = addTags
		}
	}

	return base
}

// getScheme determines the scheme (http or https) from the request.
func getScheme(req *http.Request) string {
	if req.TLS != nil || req.Header.Get("X-Forwarded-Proto") == "https" {
		return "https"
	}
	return "http"
}

// getHost determines the host (taking into account X-Forwarded-Host) from the request.
func getHost(req *http.Request) string {
	if xfh := req.Header.Get("X-Forwarded-Host"); xfh != "" {
		return xfh
	}
	return req.Host
}

// formatIntegrity converts a hex-encoded SHA256 string to an NPM integrity string.
func formatIntegrity(hashHex string) string {
	hashBytes, err := hex.DecodeString(hashHex)
	if err != nil {
		return ""
	}
	return "sha256-" + base64.StdEncoding.EncodeToString(hashBytes)
}
