package npm

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"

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

	// Check every attachment before storing any, so that a conflict rejects the
	// whole publish.
	for filename := range payload.Attachments {
		existing, err := p.artifacts.Find(newFile(repo.ID, 0, pkgName, filename))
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
	if registry.HandleInternalError(w, err) {
		return
	}

	for filename, attachment := range payload.Attachments {
		data, err := base64.StdEncoding.DecodeString(attachment.Data)
		if err != nil {
			slog.Warn("Failed to decode attachment data", "filename", filename)
			continue
		}

		if err := p.artifacts.Publish(req.Context(), newFile(repo.ID, pkg.ID, pkgName, filename), bytes.NewReader(data)); err != nil {
			slog.Error("Failed to publish file", "filename", filename, "error", err)
			continue
		}
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	w.Write([]byte(`{"success": true}`))
}
