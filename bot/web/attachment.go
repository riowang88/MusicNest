package web

// "Download to this device" for files already in the library: single tracks
// as attachments (Range-capable) and albums / playlists as a streamed zip.

import (
	"archive/zip"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"net/http"
	"os"
	"path"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/liuran001/MusicBot-Go/bot/db"
	"github.com/liuran001/MusicBot-Go/bot/library"
)

// maxZipTracks caps one zip; larger selections should be narrowed.
const maxZipTracks = 2000

// downloadFileName is "Artist - Title.ext" with characters that are unsafe
// in file names on common systems replaced.
func downloadFileName(artist, title, ext string) string {
	title = library.SanitizeComponent(title, library.UnknownTitle)
	base := title
	if a := library.SanitizeComponent(artist, ""); a != "" {
		base = a + " - " + title
	}
	ext = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(ext)), ".")
	// Keep the name well under common 255-byte limits.
	const maxBase = 180
	if len(base) > maxBase {
		cut := base[:maxBase]
		for !utf8.ValidString(cut) {
			cut = cut[:len(cut)-1]
		}
		base = strings.TrimSpace(cut)
	}
	if ext == "" {
		return base
	}
	return base + "." + ext
}

// attachmentDisposition builds a Content-Disposition header with an ASCII
// fallback filename and the exact UTF-8 name per RFC 5987 / RFC 6266.
func attachmentDisposition(name string) string {
	var fallback strings.Builder
	for _, r := range name {
		switch {
		case r == '"' || r == '\\' || r < 0x20 || r == 0x7f:
			fallback.WriteByte('_')
		case r < utf8.RuneSelf:
			fallback.WriteRune(r)
		default:
			fallback.WriteByte('_')
		}
	}
	return fmt.Sprintf(`attachment; filename="%s"; filename*=UTF-8''%s`, fallback.String(), rfc5987Escape(name))
}

// rfc5987Escape percent-encodes everything but RFC 5987 attr-chars.
func rfc5987Escape(s string) string {
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if ('a' <= c && c <= 'z') || ('A' <= c && c <= 'Z') || ('0' <= c && c <= '9') ||
			strings.IndexByte("!#$&+-.^_`|~", c) >= 0 {
			b.WriteByte(c)
			continue
		}
		b.WriteByte('%')
		b.WriteByte(hex[c>>4])
		b.WriteByte(hex[c&0x0f])
	}
	return b.String()
}

// handleLibraryDownload is GET /api/library/tracks/{id}/download: the
// library file as an attachment named "Artist - Title.ext".
func (s *Server) handleLibraryDownload(w http.ResponseWriter, r *http.Request) {
	row := s.libraryTrackFromPath(w, r)
	if row == nil {
		return
	}
	ext := row.Format
	if ext == "" {
		ext = strings.TrimPrefix(path.Ext(row.RelPath), ".")
	}
	name := downloadFileName(row.Artist, row.Title, ext)
	s.serveLibraryFileAs(w, r, row.RelPath, contentTypeForFormat(ext), attachmentDisposition(name))
}

// zipEntry is one file to put in a zip.
type zipEntry struct {
	name string // path inside the zip, slash-separated
	abs  string
}

// handleLibraryZip is GET /api/library/zip?album=&artist=: every matching
// library track (with its .lrc and the album cover.jpg) in one zip.
func (s *Server) handleLibraryZip(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	album, artist := strings.TrimSpace(q.Get("album")), strings.TrimSpace(q.Get("artist"))
	if album == "" && artist == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "album or artist is required")
		return
	}
	var rows []db.LibraryTrackModel
	for offset := 0; ; offset += 500 {
		page, total, err := s.opts.Data.ListLibraryTracksFiltered(r.Context(), db.LibraryTrackQuery{Album: album, Artist: artist, Sort: "title", Offset: offset, Limit: 500})
		if err != nil {
			writeError(w, http.StatusInternalServerError, "internal", err.Error())
			return
		}
		if total > maxZipTracks {
			writeError(w, http.StatusRequestEntityTooLarge, "too_large", fmt.Sprintf("%d tracks match; a zip holds at most %d", total, maxZipTracks))
			return
		}
		rows = append(rows, page...)
		if len(page) < 500 || int64(len(rows)) >= total {
			break
		}
	}
	if len(rows) == 0 {
		writeError(w, http.StatusNotFound, "not_found", "no library tracks match")
		return
	}
	sortAlbumRows(rows)

	folder := library.SanitizeComponent(album, "")
	if folder == "" {
		folder = library.SanitizeComponent(artist, "MusicNest")
	} else if a := library.SanitizeComponent(artist, ""); a != "" {
		folder = a + " - " + folder
	}
	var entries []zipEntry
	used := map[string]bool{}
	covers := map[string]bool{}
	for i := range rows {
		row := &rows[i]
		abs, _, err := s.libraryFile(row.RelPath)
		if err != nil {
			continue
		}
		// Several albums (artist zip) get one sub-folder each.
		dir := folder
		if album == "" {
			dir = folder + "/" + library.SanitizeComponent(row.Album, library.UnknownAlbum)
		}
		base := path.Base(row.RelPath)
		name := uniqueZipName(used, dir+"/"+base)
		entries = append(entries, zipEntry{name: name, abs: abs})
		if row.LyricsRelPath != "" {
			if labs, _, err := s.libraryFile(row.LyricsRelPath); err == nil {
				entries = append(entries, zipEntry{name: uniqueZipName(used, strings.TrimSuffix(name, path.Ext(name))+".lrc"), abs: labs})
			}
		}
		if row.CoverRelPath != "" && !covers[dir] {
			if cabs, _, err := s.libraryFile(row.CoverRelPath); err == nil {
				covers[dir] = true
				entries = append(entries, zipEntry{name: uniqueZipName(used, dir+"/"+library.CoverFileName), abs: cabs})
			}
		}
	}
	if len(entries) == 0 {
		writeError(w, http.StatusNotFound, "not_found", "no library files found")
		return
	}
	s.writeZip(w, r, folder+".zip", entries, 0)
}

// handlePlaylistZip is GET /api/playlists/{id}/zip: the playlist's items
// that are in the library, numbered in playlist order, with their .lrc.
// Items not downloaded yet are skipped (X-MusicNest-Missing says how many).
func (s *Server) handlePlaylistZip(w http.ResponseWriter, r *http.Request) {
	p := s.playlistFromPath(w, r)
	if p == nil {
		return
	}
	items, err := s.opts.Data.ListPlaylistItems(r.Context(), p.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	folder := library.SanitizeComponent(p.Name, "Playlist")
	width := len(fmt.Sprint(len(items)))
	if width < 2 {
		width = 2
	}
	var entries []zipEntry
	used := map[string]bool{}
	missing, n := 0, 0
	for _, it := range items {
		row, err := s.opts.Data.GetLibraryTrack(r.Context(), it.Platform, it.TrackID)
		if err != nil || row == nil {
			missing++
			continue
		}
		abs, _, err := s.libraryFile(row.RelPath)
		if err != nil {
			missing++
			continue
		}
		if n >= maxZipTracks {
			missing++
			continue
		}
		n++
		ext := strings.TrimPrefix(path.Ext(row.RelPath), ".")
		base := fmt.Sprintf("%0*d %s", width, n, downloadFileName(row.Artist, row.Title, ext))
		name := uniqueZipName(used, folder+"/"+base)
		entries = append(entries, zipEntry{name: name, abs: abs})
		if row.LyricsRelPath != "" {
			if labs, _, err := s.libraryFile(row.LyricsRelPath); err == nil {
				entries = append(entries, zipEntry{name: uniqueZipName(used, strings.TrimSuffix(name, path.Ext(name))+".lrc"), abs: labs})
			}
		}
	}
	if n == 0 {
		writeError(w, http.StatusNotFound, "not_found", "no playlist item is in the library yet; download them to the NAS first")
		return
	}
	s.writeZip(w, r, folder+".zip", entries, missing)
}

func sortAlbumRows(rows []db.LibraryTrackModel) {
	less := func(a, b *db.LibraryTrackModel) bool {
		if a.Album != b.Album {
			return a.Album < b.Album
		}
		da, dbn := max(a.DiscNumber, 1), max(b.DiscNumber, 1)
		if da != dbn {
			return da < dbn
		}
		if a.TrackNumber != b.TrackNumber {
			return a.TrackNumber < b.TrackNumber
		}
		return a.RelPath < b.RelPath
	}
	for i := 1; i < len(rows); i++ { // insertion sort: small, keeps it stable
		for j := i; j > 0 && less(&rows[j], &rows[j-1]); j-- {
			rows[j], rows[j-1] = rows[j-1], rows[j]
		}
	}
}

func uniqueZipName(used map[string]bool, name string) string {
	if !used[name] {
		used[name] = true
		return name
	}
	ext := path.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	for i := 2; ; i++ {
		cand := fmt.Sprintf("%s (%d)%s", stem, i, ext)
		if !used[cand] {
			used[cand] = true
			return cand
		}
	}
}

// writeZip streams entries as a stored (uncompressed: audio does not
// compress) zip without a temp file. Each file is read twice, once for its
// CRC-32, so every local header carries the real sizes and CRC (no data
// descriptors, which some unzip tools mishandle for stored entries).
func (s *Server) writeZip(w http.ResponseWriter, r *http.Request, name string, entries []zipEntry, missing int) {
	h := w.Header()
	h.Set("Content-Type", "application/zip")
	h.Set("Content-Disposition", attachmentDisposition(name))
	h.Set("Cache-Control", "private, no-store")
	h.Set("X-MusicNest-Missing", fmt.Sprint(missing))
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodHead {
		return
	}
	zw := zip.NewWriter(w)
	for _, e := range entries {
		if r.Context().Err() != nil {
			return
		}
		if err := addZipFile(zw, e); err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				s.logWarn("zip download aborted", "entry", e.name, "error", err)
				return // headers are out; a truncated zip is all we can do
			}
		}
	}
	if err := zw.Close(); err != nil {
		s.logWarn("zip download: finish failed", "error", err)
	}
}

func addZipFile(zw *zip.Writer, e zipEntry) error {
	f, err := os.Open(e.abs)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	crc := crc32.NewIEEE()
	n, err := io.Copy(crc, f)
	if err != nil {
		return err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	fh := &zip.FileHeader{
		Name:               e.name,
		Method:             zip.Store,
		CRC32:              crc.Sum32(),
		CompressedSize64:   uint64(n),
		UncompressedSize64: uint64(n),
	}
	if utf8.ValidString(e.name) && !isASCII(e.name) {
		fh.Flags |= 0x800 // names are UTF-8
	}
	fh.ModifiedDate, fh.ModifiedTime = msDosTime(st.ModTime())
	fh.SetMode(0o644)
	out, err := zw.CreateRaw(fh)
	if err != nil {
		return err
	}
	if _, err := io.CopyN(out, f, n); err != nil {
		return err
	}
	return nil
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

func msDosTime(t time.Time) (date, tm uint16) {
	t = t.Local()
	if t.Year() < 1980 {
		t = time.Date(1980, 1, 1, 0, 0, 0, 0, time.Local)
	}
	date = uint16(t.Day() + int(t.Month())<<5 + (t.Year()-1980)<<9)
	tm = uint16(t.Second()/2 + t.Minute()<<5 + t.Hour()<<11)
	return
}

// serveLibraryFileAs is serveLibraryFile with a Content-Disposition, set
// only once the file is known to exist (errors stay JSON, not attachments).
func (s *Server) serveLibraryFileAs(w http.ResponseWriter, r *http.Request, rel, contentType, disposition string) {
	if _, _, err := s.libraryFile(rel); err == nil && disposition != "" {
		w.Header().Set("Content-Disposition", disposition)
	}
	s.serveLibraryFile(w, r, rel, contentType)
}
