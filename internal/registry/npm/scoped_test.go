package npm

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"valisgo/internal/domain"
	"valisgo/internal/testutil/registrytest"
)

// install does what npm does: request metadata with an encoded slash, then
// download the tarball from the URL in that metadata.
func install(t *testing.T, env *registrytest.Env, repo *domain.Repository, name, version string) string {
	t.Helper()
	rec := env.Get(repo, "/"+strings.Replace(name, "/", "%2f", 1))
	if rec.Code != http.StatusOK {
		t.Fatalf("metadata for %s: expected 200, got %d: %s", name, rec.Code, rec.Body.String())
	}
	var meta PackageMetadata
	if err := json.Unmarshal(rec.Body.Bytes(), &meta); err != nil {
		t.Fatalf("metadata for %s: %v", name, err)
	}
	v, ok := meta.Versions[version]
	if !ok {
		t.Fatalf("metadata for %s has no version %s: %s", name, version, rec.Body.String())
	}
	u, err := url.Parse(v.Dist.Tarball)
	if err != nil {
		t.Fatal(err)
	}
	// The link may point to a member of a virtual repository.
	parts := strings.SplitN(u.Path, "/", 6) // "", registries, name, repositories, name, rest
	for _, m := range repo.VirtualMembers {
		if m.MemberRepo.Name == parts[4] {
			repo = &m.MemberRepo
		}
	}
	rec = env.Get(repo, "/"+parts[5])
	if rec.Code != http.StatusOK {
		t.Fatalf("tarball %s: expected 200, got %d: %s", u.Path, rec.Code, rec.Body.String())
	}
	return rec.Body.String()
}

func newScopedUpstream(t *testing.T) *registrytest.Upstream {
	t.Helper()
	return registrytest.NewUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		name, _, isTarball := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/-/")
		if isTarball {
			fmt.Fprintf(w, "tarball of %s", name)
			return
		}
		fmt.Fprintf(w, `{"name":%q,"versions":{"7.0.0":{"dist":{"tarball":"http://%s/%s/-/core-7.0.0.tgz"}}}}`, name, r.Host, name)
	})
}

func TestScopedPackages(t *testing.T) {
	env, local := newEnv(t), registrytest.Local()
	proxied := registrytest.Proxy(newScopedUpstream(t).URL)
	virtual := registrytest.Virtual(local, proxied)

	publish := func(content string) int {
		return env.Do(local, publishRequest(t, "/@acme%2flib", "@acme/lib", "1.0.0", "@acme/lib-1.0.0.tgz", content)).Code
	}
	if got := publish("original"); got != http.StatusCreated {
		t.Fatalf("publish: expected 201, got %d", got)
	}
	if got := publish("replaced"); got != http.StatusConflict {
		t.Errorf("republish: expected 409, got %d", got)
	}
	if got := install(t, env, local, "@acme/lib", "1.0.0"); got != "original" {
		t.Errorf("install from local: got %q", got)
	}
	if got := install(t, env, virtual, "@acme/lib", "1.0.0"); got != "original" {
		t.Errorf("install from virtual: got %q", got)
	}

	// All three packages have a tarball called core-7.0.0.tgz. The second pass
	// is served from the cache.
	for _, pass := range []string{"upstream", "cache"} {
		for _, name := range []string{"@a/core", "@b/core", "core"} {
			if got, want := install(t, env, proxied, name, "7.0.0"), "tarball of "+name; got != want {
				t.Errorf("install %s from %s: got %q, want %q", name, pass, got, want)
			}
		}
	}

	rec := env.Get(virtual, "/@acme/lib/-/lib-1.0.0.tgz")
	if rec.Code != http.StatusOK || rec.Body.String() != "original" {
		t.Errorf("tarball through virtual: got %d %q", rec.Code, rec.Body.String())
	}
}

// Files stored before scoped packages worked must stay usable.
func TestScopedPackagesStoredByOlderVersions(t *testing.T) {
	env, repo := newEnv(t), registrytest.Local()
	proxied := registrytest.Proxy(newScopedUpstream(t).URL)

	store := func(repoID uint, name, version, filename, content string) {
		t.Helper()
		pkg := &domain.Package{Name: name, NormalizedName: name, RepositoryID: repoID}
		if err := env.Packages.Create(pkg); err != nil {
			t.Fatal(err)
		}
		key := fmt.Sprintf("%d/%s", repoID, filename)
		if err := env.Storage.Put(context.Background(), key, strings.NewReader(content)); err != nil {
			t.Fatal(err)
		}
		if err := env.Files.Create(&domain.PackageFile{PackageID: pkg.ID, Version: version, Filename: filename, BlobKey: key, Hash: "00"}); err != nil {
			t.Fatal(err)
		}
	}

	// Published locally: the version was recorded as "unknown".
	store(repo.ID, "@acme/lib", "unknown", "@acme/lib-1.0.0.tgz", "old publish")
	if got := install(t, env, repo, "@acme/lib", "1.0.0"); got != "old publish" {
		t.Errorf("got %q", got)
	}

	// Cached by a proxy: the scope was missing, so the unscoped package of the
	// same name was served this file.
	store(proxied.ID, "@a/core", "7.0.0", "core-7.0.0.tgz", "tarball of @a/core")
	for _, name := range []string{"core", "@a/core"} {
		if got, want := install(t, env, proxied, name, "7.0.0"), "tarball of "+name; got != want {
			t.Errorf("install %s: got %q, want %q", name, got, want)
		}
	}
}
