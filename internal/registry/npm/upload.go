package npm

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"valisgo/internal/artifact"
	"valisgo/internal/domain"
	"valisgo/internal/registry"
)

func (p *NPMProtocol) handleUpload(w http.ResponseWriter, req *http.Request) {
	repo := domain.RepositoryFromContext(req.Context())
	slog.Info("Handling NPM package upload", "repository", repo.Name)

	if repo.Type == domain.RepositoryTypeVirtual {
		http.Error(w, "cannot upload to virtual repository", http.StatusBadRequest)
		return
	}

	var payload PublishPayload
	if err := json.NewDecoder(req.Body).Decode(&payload); err != nil {
		slog.Warn("Failed to parse NPM publish payload", "error", err)
		http.Error(w, "invalid json payload", http.StatusBadRequest)
		return
	}

	if err := validatePublish(req, &payload); err != nil {
		slog.Warn("Rejected NPM publish", "error", err, "package", payload.Name, "repository", repo.Name)
		http.Error(w, fmt.Sprintf(`{"error": %q}`, err.Error()), http.StatusBadRequest)
		return
	}

	pkgName := payload.Name

	decoded := make(map[string][]byte, len(payload.Attachments))
	for filename, attachment := range payload.Attachments {
		data, err := base64.StdEncoding.DecodeString(attachment.Data)
		if err != nil {
			slog.Warn("Failed to decode attachment data", "filename", filename, "error", err)
			http.Error(w, `{"error": "invalid attachment data"}`, http.StatusBadRequest)
			return
		}
		decoded[filename] = data
	}

	// Check every attachment before storing any, so that a conflict rejects the
	// whole publish.
	for filename := range decoded {
		existing, err := p.findFile(repo.ID, pkgName, filename)
		if registry.HandleInternalError(w, err) {
			return
		}
		if existing != nil {
			slog.Warn("File already exists", "filename", filename, "repository", repo.Name)
			http.Error(w, `{"error": "file already exists"}`, http.StatusConflict)
			return
		}
	}

	pkg, err := p.artifacts.EnsurePackage(repo.ID, pkgName, pkgName)
	if err != nil {
		slog.Error("Failed to get or create package", "package", pkgName, "repository", repo.Name, "error", err)
	}
	if registry.HandleInternalError(w, err) {
		return
	}

	for filename, data := range decoded {
		err := p.artifacts.Publish(req.Context(), newFile(repo.ID, pkg.ID, pkgName, filename), bytes.NewReader(data))
		if errors.Is(err, artifact.ErrExists) {
			slog.Warn("File already exists", "filename", filename, "repository", repo.Name)
			http.Error(w, `{"error": "file already exists"}`, http.StatusConflict)
			return
		}
		if err != nil {
			slog.Error("Failed to publish file", "filename", filename, "error", err)
		}
		if registry.HandleInternalError(w, err) {
			return
		}
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	w.Write([]byte(`{"success": true}`))
}
