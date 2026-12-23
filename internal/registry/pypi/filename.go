package pypi

import (
	"errors"
	"regexp"
	"strings"
)

var (
	errInvalidFilename = errors.New("invalid distribution filename")
	errInvalidVersion  = errors.New("version is not valid under PEP 440")
	errFilenameTarget  = errors.New("filename does not match package name and version")

	safeFilenameRegex = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+!-]*$`)

	// pep440Regex follows the pattern in the version specifiers specification.
	pep440Regex = regexp.MustCompile(`^v?(?:([0-9]+)!)?([0-9]+(?:\.[0-9]+)*)` +
		`(?:[-_.]?(alpha|a|beta|b|preview|pre|c|rc)[-_.]?([0-9]*))?` +
		`(?:-([0-9]+)|[-_.]?(post|rev|r)[-_.]?([0-9]*))?` +
		`(?:[-_.]?(dev)[-_.]?([0-9]*))?` +
		`(?:\+([a-z0-9]+(?:[-_.][a-z0-9]+)*))?$`)
	preReleaseLabels = map[string]string{
		"alpha": "a", "a": "a", "beta": "b", "b": "b",
		"c": "rc", "rc": "rc", "pre": "rc", "preview": "rc",
	}
	localSeparatorRegex = regexp.MustCompile(`[-_]`)
)

func trimNumber(n string) string {
	if n = strings.TrimLeft(n, "0"); n == "" {
		return "0"
	}
	return n
}

// versionKey returns a string that is equal for equivalent PEP 440 versions
// (such as "1.0", "v1.0.0", and "1"), and false if the version is not valid.
func versionKey(version string) (string, bool) {
	m := pep440Regex.FindStringSubmatch(strings.ToLower(strings.TrimSpace(version)))
	if m == nil {
		return "", false
	}

	release := strings.Split(m[2], ".")
	for i := range release {
		release[i] = trimNumber(release[i])
	}
	for len(release) > 1 && release[len(release)-1] == "0" {
		release = release[:len(release)-1]
	}

	key := trimNumber(m[1]) + "!" + strings.Join(release, ".")
	if m[3] != "" {
		key += preReleaseLabels[m[3]] + trimNumber(m[4])
	}
	if m[5] != "" {
		key += ".post" + trimNumber(m[5])
	} else if m[6] != "" {
		key += ".post" + trimNumber(m[7])
	}
	if m[8] != "" {
		key += ".dev" + trimNumber(m[9])
	}
	if m[10] != "" {
		key += "+" + localSeparatorRegex.ReplaceAllString(m[10], ".")
	}
	return key, true
}

// packagesFromFilename returns the normalized names of the packages a
// distribution filename may belong to. There can be several for source
// distributions, because both name and version may contain "-".
func packagesFromFilename(filename string) []string {
	for _, ext := range []string{".whl", ".egg"} {
		if base, found := strings.CutSuffix(filename, ext); found {
			name, _, _ := strings.Cut(base, "-")
			return []string{NormalizeName(name)}
		}
	}

	var names []string
	for _, ext := range []string{".tar.gz", ".zip", ".tar.bz2"} {
		base, found := strings.CutSuffix(filename, ext)
		if !found {
			continue
		}
		for i, c := range base {
			if c != '-' {
				continue
			}
			if _, ok := versionKey(base[i+1:]); ok {
				names = append(names, NormalizeName(base[:i]))
			}
		}
	}
	return names
}

// validateFilename checks that a distribution filename belongs to the declared
// package and version. Names and versions are compared in normalized form
// because build tools spell them differently ("My.Package" may be uploaded as
// "my_package-1.0.tar.gz" or "My.Package-1.0.tar.gz").
func validateFilename(filename, normalizedName, version string) error {
	if !safeFilenameRegex.MatchString(filename) {
		return errInvalidFilename
	}
	want, ok := versionKey(version)
	if !ok {
		return errInvalidVersion
	}
	matches := func(name, version string) bool {
		got, ok := versionKey(version)
		return ok && got == want && NormalizeName(name) == normalizedName
	}

	for _, ext := range []string{".whl", ".egg"} {
		base, found := strings.CutSuffix(filename, ext)
		if !found {
			continue
		}
		// Built distributions escape "-" inside each part, so it only separates
		// them: name-version[-build]-python-abi-platform.whl.
		parts := strings.Split(base, "-")
		if ext == ".whl" && len(parts) != 5 && len(parts) != 6 {
			return errInvalidFilename
		}
		if len(parts) < 2 || !matches(parts[0], parts[1]) {
			return errFilenameTarget
		}
		return nil
	}

	for _, ext := range []string{".tar.gz", ".zip", ".tar.bz2"} {
		base, found := strings.CutSuffix(filename, ext)
		if !found {
			continue
		}
		// Older source distributions keep "-" in the name, so try every split.
		for i, c := range base {
			if c == '-' && matches(base[:i], base[i+1:]) {
				return nil
			}
		}
		return errFilenameTarget
	}

	return errInvalidFilename
}
