package httpapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/farravid/farranest/internal/audit"
)

const maxServiceImage = 256 << 10

// An SVG is a document: opened by its address it could run scripts or load
// things. With this it can do neither, so it is kept as it came.
const serviceImageCSP = "default-src 'none'; style-src 'unsafe-inline'; img-src data:; sandbox"

type serviceImage struct {
	Type string `json:"type"`
	Data []byte `json:"data"`
}

func (i serviceImage) hash() string {
	sum := sha256.Sum256(i.Data)
	return hex.EncodeToString(sum[:8])
}

// imageUndo is the image a card had, nil for none. createdAt tells the card
// from a later one with the same id.
type imageUndo struct {
	ID        int64         `json:"id"`
	CreatedAt int64         `json:"createdAt"`
	Image     *serviceImage `json:"image"`
}

// imageType goes by the content: the name and the type the browser sends are
// the uploader's word. Empty when it is none of the accepted ones.
func imageType(data []byte) string {
	switch t := http.DetectContentType(data); t {
	case "image/png", "image/jpeg", "image/webp":
		return t
	}
	d := xml.NewDecoder(bytes.NewReader(data))
	d.Strict = false // drawing programs leave entities in the root's namespaces
	d.CharsetReader = func(_ string, in io.Reader) (io.Reader, error) { return in, nil }
	for {
		tok, err := d.Token()
		if err != nil {
			return ""
		}
		if root, ok := tok.(xml.StartElement); ok {
			if root.Name.Local == "svg" {
				return "image/svg+xml"
			}
			return ""
		}
	}
}

// imageAddress changes with the image, so the browser can keep it for good. It
// is relative, like every address the web asks for.
func imageAddress(id int64, hash string) string {
	return fmt.Sprintf("api/v1/services/%d/image?v=%s", id, hash)
}

func (s *Server) imageHashes(ctx context.Context) (map[int64]string, error) {
	rows, err := s.Store.DB.QueryContext(ctx, `SELECT service_id, hash FROM service_images`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]string{}
	for rows.Next() {
		var id int64
		var hash string
		if err := rows.Scan(&id, &hash); err != nil {
			return nil, err
		}
		out[id] = hash
	}
	return out, rows.Err()
}

// serviceImageOf is the image of a card, or nil.
func (s *Server) serviceImageOf(ctx context.Context, id int64) *serviceImage {
	var i serviceImage
	if s.Store.DB.QueryRowContext(ctx, `SELECT type, data FROM service_images WHERE service_id=?`, id).Scan(&i.Type, &i.Data) != nil {
		return nil
	}
	return &i
}

// putServiceImage leaves the card with this image, or without one if nil.
func (s *Server) putServiceImage(ctx context.Context, id int64, i *serviceImage) error {
	if i == nil {
		_, err := s.Store.DB.ExecContext(ctx, `DELETE FROM service_images WHERE service_id=?`, id)
		return err
	}
	_, err := s.Store.DB.ExecContext(ctx, `INSERT INTO service_images(service_id,hash,type,data) VALUES(?,?,?,?)
		ON CONFLICT(service_id) DO UPDATE SET hash=excluded.hash, type=excluded.type, data=excluded.data`, id, i.hash(), i.Type, i.Data)
	return err
}

func (s *Server) serviceImageGet(w http.ResponseWriter, r *http.Request, c *req) {
	id, _ := pathID(r)
	i := s.serviceImageOf(r.Context(), id)
	if i == nil {
		writeErr(w, 404, "not_found", "That service has no image of its own")
		return
	}
	h := w.Header()
	h.Set("Content-Security-Policy", serviceImageCSP)
	h.Set("Content-Type", i.Type)
	// No CSP stops <link rel="preconnect"> or "dns-prefetch". Downloaded instead
	// of opened, the file is not read; <img> ignores this.
	h.Set("Content-Disposition", "attachment")
	if r.URL.Query().Get("v") == i.hash() {
		h.Set("Cache-Control", "private, max-age=31536000, immutable")
	}
	w.Write(i.Data)
}

func (s *Server) serviceImageSet(w http.ResponseWriter, r *http.Request, c *req) {
	r.Body = http.MaxBytesReader(w, r.Body, maxServiceImage+64<<10) // the rest is the form around it
	file, _, err := r.FormFile("file")
	var data []byte
	if err == nil {
		defer file.Close()
		data, err = io.ReadAll(file)
	}
	var tooBig *http.MaxBytesError
	switch {
	case errors.As(err, &tooBig) || len(data) > maxServiceImage:
		writeErr(w, 413, "too_large", "The image can be up to 256 KB")
		return
	case err != nil:
		writeErr(w, 400, "no_file", "Send the image in the \"file\" field")
		return
	}
	i := serviceImage{Type: imageType(data), Data: data}
	if i.Type == "" {
		writeErr(w, 400, "bad_image", "The image must be an SVG, PNG, JPEG or WebP file")
		return
	}
	if s.changeServiceImage(w, r, c, &i, "Image of “%s” changed") {
		id, _ := pathID(r)
		writeJSON(w, 200, map[string]string{"image": imageAddress(id, i.hash())})
	}
}

func (s *Server) serviceImageDelete(w http.ResponseWriter, r *http.Request, c *req) {
	if s.changeServiceImage(w, r, c, nil, "Image of “%s” removed") {
		w.WriteHeader(204)
	}
}

func (s *Server) changeServiceImage(w http.ResponseWriter, r *http.Request, c *req, i *serviceImage, summary string) bool {
	ctx := r.Context()
	id, _ := pathID(r)
	row, err := s.loadService(ctx, id)
	if err != nil {
		writeErr(w, 404, "not_found", "That service no longer exists")
		return false
	}
	undo := imageUndo{id, row.CreatedAt, s.serviceImageOf(ctx, id)}
	if i == nil && undo.Image == nil {
		return true
	}
	if err := s.putServiceImage(ctx, id, i); err != nil {
		writeErr(w, 500, "internal", err.Error())
		return false
	}
	// Not service.update: the card goes on following its route and its
	// container (serviceEditedByPerson).
	s.Audit.Record(ctx, c.actor(), "service.image", fmt.Sprintf("service:%d", id), fmt.Sprintf(summary, row.Name), audit.NewUndo("service.image", undo))
	s.Hub.Publish("services", map[string]int64{"id": id})
	return true
}

func (s *Server) registerImageUndo() {
	s.Audit.HandleBack("service.image", func(ctx context.Context, data json.RawMessage) *audit.Undo {
		var d imageUndo
		json.Unmarshal(data, &d)
		return audit.NewUndo("service.image", imageUndo{d.ID, d.CreatedAt, s.serviceImageOf(ctx, d.ID)})
	}, func(ctx context.Context, data json.RawMessage) error {
		var d imageUndo
		if err := json.Unmarshal(data, &d); err != nil {
			return err
		}
		if now, err := s.loadService(ctx, d.ID); err != nil || now.CreatedAt != d.CreatedAt {
			return errors.New("That service no longer exists") // capital: the catalogue translates it by this text
		}
		return s.putServiceImage(ctx, d.ID, d.Image)
	})
}
