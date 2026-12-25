package registrytest

import (
	"context"
	"errors"
	"io"
	"slices"
	"sync"
	"testing"

	"valisgo/internal/domain"
	"valisgo/internal/storage"

	"gocloud.dev/blob"
)

var errDuplicateKey = errors.New("duplicate key value violates unique constraint")

// RegistryStore keeps registries in memory and enforces the unique name index
// of the real table. Set AllErr, GetErr, and CreateErr only while no request is
// running.
type RegistryStore struct {
	AllErr    error // returned by All if set
	GetErr    error // returned by GetByName if set
	CreateErr error // returned by Create if set

	mu         sync.Mutex
	nextID     uint
	registries []*domain.Registry
}

func (s *RegistryStore) All() ([]*domain.Registry, error) {
	if s.AllErr != nil {
		return nil, s.AllErr
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]*domain.Registry{}, s.registries...), nil
}

func (s *RegistryStore) GetByName(name string) (*domain.Registry, error) {
	if s.GetErr != nil {
		return nil, s.GetErr
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if i := slices.IndexFunc(s.registries, func(r *domain.Registry) bool { return r.Name == name }); i >= 0 {
		return s.registries[i], nil
	}
	return nil, nil
}

func (s *RegistryStore) Create(registry *domain.Registry) error {
	if s.CreateErr != nil {
		return s.CreateErr
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if registry.ID != 0 && slices.ContainsFunc(s.registries, func(r *domain.Registry) bool { return r.ID == registry.ID }) {
		return errDuplicateKey
	}
	if slices.ContainsFunc(s.registries, func(r *domain.Registry) bool { return r.Name == registry.Name }) {
		return errDuplicateKey
	}
	if registry.Format == "" {
		registry.Format = domain.FormatFile
	}
	if registry.ID == 0 {
		s.nextID++
		registry.ID = s.nextID
	} else if registry.ID > s.nextID {
		s.nextID = registry.ID
	}
	s.registries = append(s.registries, registry)
	return nil
}

// RepositoryStore keeps repositories in memory and enforces the unique
// (name, registry_id) index of the real table. Set AllErr, GetErr, ListErr, and
// CreateErr only while no request is running.
type RepositoryStore struct {
	AllErr    error // returned by All if set
	GetErr    error // returned by GetByNameAndRegistryID if set
	ListErr   error // returned by ListByRegistryID if set
	CreateErr error // returned by Create if set

	mu     sync.Mutex
	nextID uint
	repos  []*domain.Repository
}

func (s *RepositoryStore) All() ([]*domain.Repository, error) {
	if s.AllErr != nil {
		return nil, s.AllErr
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]*domain.Repository{}, s.repos...), nil
}

func (s *RepositoryStore) GetByNameAndRegistryID(name string, registryID uint) (*domain.Repository, error) {
	if s.GetErr != nil {
		return nil, s.GetErr
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if i := slices.IndexFunc(s.repos, func(r *domain.Repository) bool {
		return r.Name == name && r.RegistryID == registryID
	}); i >= 0 {
		return s.repos[i], nil
	}
	return nil, nil
}

func (s *RepositoryStore) ListByRegistryID(registryID uint) ([]*domain.Repository, error) {
	if s.ListErr != nil {
		return nil, s.ListErr
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []*domain.Repository{}
	for _, r := range s.repos {
		if r.RegistryID == registryID {
			out = append(out, r)
		}
	}
	return out, nil
}

func (s *RepositoryStore) Create(repo *domain.Repository) error {
	if s.CreateErr != nil {
		return s.CreateErr
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if repo.ID != 0 && slices.ContainsFunc(s.repos, func(r *domain.Repository) bool { return r.ID == repo.ID }) {
		return errDuplicateKey
	}
	if slices.ContainsFunc(s.repos, func(r *domain.Repository) bool {
		return r.Name == repo.Name && r.RegistryID == repo.RegistryID
	}) {
		return errDuplicateKey
	}
	if repo.Type == "" {
		repo.Type = domain.RepositoryTypeLocal
	}
	if repo.ID == 0 {
		s.nextID++
		repo.ID = s.nextID
	} else if repo.ID > s.nextID {
		s.nextID = repo.ID
	}
	s.repos = append(s.repos, repo)
	return nil
}

// PackageStore keeps packages in memory and enforces the unique index of the
// real table. Methods that it does not implement panic. Set GetErr only while no
// request is running.
type PackageStore struct {
	domain.PackageStore
	GetErr error // returned by GetByNormalizedNameAndRepository if set

	mu   sync.Mutex
	pkgs []*domain.Package
}

// All returns every package in the order of creation.
func (s *PackageStore) All() []*domain.Package {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.pkgs)
}

func (s *PackageStore) find(match func(*domain.Package) bool) *domain.Package {
	s.mu.Lock()
	defer s.mu.Unlock()
	if i := slices.IndexFunc(s.pkgs, match); i >= 0 {
		return s.pkgs[i]
	}
	return nil
}

func (s *PackageStore) GetByNormalizedNameAndRepository(name string, repoID uint) (*domain.Package, error) {
	if s.GetErr != nil {
		return nil, s.GetErr
	}
	return s.find(func(p *domain.Package) bool { return p.NormalizedName == name && p.RepositoryID == repoID }), nil
}

func (s *PackageStore) Create(pkg *domain.Package) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if slices.ContainsFunc(s.pkgs, func(p *domain.Package) bool {
		return p.NormalizedName == pkg.NormalizedName && p.RepositoryID == pkg.RepositoryID
	}) {
		return errDuplicateKey
	}
	pkg.ID = uint(len(s.pkgs) + 1)
	s.pkgs = append(s.pkgs, pkg)
	return nil
}

// FileStore keeps package files in memory and enforces the unique index of the
// real table. Set ListErr, CreateErr, and HideExisting only while no request is
// running.
type FileStore struct {
	ListErr   error // returned by ListByPackage if set
	CreateErr error // returned by Create if set

	// HideExisting makes lookups miss while Create still hits the unique index,
	// as happens when another upload commits between the check and the insert.
	HideExisting bool

	packages *PackageStore
	mu       sync.Mutex
	files    []*domain.PackageFile
}

// All returns every file in the order of creation.
func (s *FileStore) All() []*domain.PackageFile {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.files)
}

func (s *FileStore) lookup(match func(*domain.PackageFile) bool) []*domain.PackageFile {
	if s.HideExisting {
		return nil
	}
	return slices.DeleteFunc(s.All(), func(f *domain.PackageFile) bool { return !match(f) })
}

func first(files []*domain.PackageFile) *domain.PackageFile {
	if len(files) == 0 {
		return nil
	}
	return files[0]
}

func (s *FileStore) GetByFilenameAndPackage(filename string, packageID uint) (*domain.PackageFile, error) {
	return first(s.lookup(func(f *domain.PackageFile) bool {
		return f.Filename == filename && f.PackageID == packageID
	})), nil
}

func (s *FileStore) GetByFilenameAndRepository(filename string, repoID uint) (*domain.PackageFile, error) {
	return first(s.lookup(func(f *domain.PackageFile) bool {
		return f.Filename == filename && s.packages.find(func(p *domain.Package) bool {
			return p.ID == f.PackageID && p.RepositoryID == repoID
		}) != nil
	})), nil
}

func (s *FileStore) ListByPackage(packageID uint) ([]*domain.PackageFile, error) {
	if s.ListErr != nil {
		return nil, s.ListErr
	}
	return s.lookup(func(f *domain.PackageFile) bool { return f.PackageID == packageID }), nil
}

func (s *FileStore) Create(file *domain.PackageFile) error {
	if s.CreateErr != nil {
		return s.CreateErr
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if slices.ContainsFunc(s.files, func(f *domain.PackageFile) bool {
		return f.Filename == file.Filename && f.PackageID == file.PackageID
	}) {
		return errDuplicateKey
	}
	file.ID = uint(len(s.files) + 1)
	s.files = append(s.files, file)
	return nil
}

// Storage keeps blobs in a temporary directory. Set PutErr only while no
// request is running.
type Storage struct {
	storage.Storage
	PutErr error // returned by Put if set

	bucket *blob.Bucket
}

func (s *Storage) Put(ctx context.Context, key string, data io.Reader) error {
	if s.PutErr != nil {
		return s.PutErr
	}
	return s.Storage.Put(ctx, key, data)
}

func (s *Storage) keys(t testing.TB) []string {
	t.Helper()
	var keys []string
	for it := s.bucket.List(nil); ; {
		obj, err := it.Next(context.Background())
		if errors.Is(err, io.EOF) {
			return keys
		}
		if err != nil {
			t.Fatalf("failed to list blobs: %v", err)
		}
		keys = append(keys, obj.Key)
	}
}
