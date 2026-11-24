package backup

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"modernc.org/sqlite"
)

const (
	defaultRetainDays = 14
	archivePrefix     = "factory-backup-"
)

// Options configures a consistent snapshot of one project factory directory.
type Options struct {
	Root       string
	Project    string
	OutputDir  string
	RetainDays int
	Now        time.Time
}

// Result describes the archive written by Snapshot.
type Result struct {
	ArchivePath string
	Project     string
	CreatedAt   time.Time
}

// Snapshot writes a gzipped tar of factory.yaml, the stamped compose/README,
// .devcontainer, a consistent SQLite copy of state/factory.db, and
// state/artifacts. Sandbox workspaces and the rest of state/ are left behind.
// .env is never included. The snapshot is safe while the factory database is open.
func Snapshot(ctx context.Context, opt Options) (Result, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	root, err := filepath.Abs(strings.TrimSpace(opt.Root))
	if err != nil {
		return Result{}, fmt.Errorf("backup: root: %w", err)
	}
	if st, statErr := os.Stat(filepath.Join(root, "factory.yaml")); statErr != nil || st.IsDir() {
		return Result{}, fmt.Errorf("backup: factory.yaml is required in %s", root)
	}
	dbPath := filepath.Join(root, "state", "factory.db")
	if st, statErr := os.Stat(dbPath); statErr != nil || st.IsDir() {
		return Result{}, fmt.Errorf("backup: state/factory.db is required in %s", root)
	}
	project := sanitizeProject(opt.Project)
	if project == "" {
		project = sanitizeProject(filepath.Base(root))
	}
	if project == "" {
		return Result{}, errors.New("backup: project name is required")
	}
	outDir := strings.TrimSpace(opt.OutputDir)
	if outDir == "" {
		return Result{}, errors.New("backup: output directory is required")
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return Result{}, fmt.Errorf("backup: create output dir: %w", err)
	}
	now := opt.Now
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	retain := opt.RetainDays
	if retain <= 0 {
		retain = defaultRetainDays
	}

	tmp, err := os.MkdirTemp("", "factory-backup-*")
	if err != nil {
		return Result{}, err
	}
	defer os.RemoveAll(tmp)

	snapDB := filepath.Join(tmp, "factory.db")
	if err := snapshotSQLite(ctx, dbPath, snapDB); err != nil {
		return Result{}, err
	}

	name := fmt.Sprintf("%s%s-%s.tar.gz", archivePrefix, project, now.Format("20060102T150405Z"))
	archivePath := filepath.Join(outDir, name)
	if err := writeArchive(archivePath, root, snapDB, project, now); err != nil {
		_ = os.Remove(archivePath)
		return Result{}, err
	}
	if err := pruneArchives(outDir, project, now.AddDate(0, 0, -retain)); err != nil {
		return Result{}, err
	}
	return Result{ArchivePath: archivePath, Project: project, CreatedAt: now}, nil
}

// Restore extracts an archive into dest. .env entries are skipped even if an
// archive contains one. The caller places secrets from the password manager.
func Restore(archivePath, dest string) error {
	archivePath = strings.TrimSpace(archivePath)
	dest = strings.TrimSpace(dest)
	if archivePath == "" || dest == "" {
		return errors.New("backup: archive and dest are required")
	}
	f, err := os.Open(archivePath)
	if err != nil {
		return fmt.Errorf("backup: open archive: %w", err)
	}
	defer f.Close()

	gz, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("backup: gzip: %w", err)
	}
	defer gz.Close()

	if err := os.MkdirAll(dest, 0o755); err != nil {
		return err
	}
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("backup: tar: %w", err)
		}
		name := filepath.ToSlash(hdr.Name)
		if name == "" || name == "." || strings.HasPrefix(name, "/") || strings.Contains(name, "../") || name == ".." {
			return fmt.Errorf("backup: refusing path %q", hdr.Name)
		}
		if isSecretPath(name) {
			continue
		}
		target := filepath.Join(dest, filepath.FromSlash(name))
		if !strings.HasPrefix(filepath.Clean(target)+string(os.PathSeparator), filepath.Clean(dest)+string(os.PathSeparator)) && filepath.Clean(target) != filepath.Clean(dest) {
			return fmt.Errorf("backup: path escapes dest: %q", hdr.Name)
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			perm := restoreFileMode(name)
			out, err := os.OpenFile(target, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, perm)
			if err != nil {
				return err
			}
			if _, err := io.Copy(out, tr); err != nil {
				_ = out.Close()
				return err
			}
			if err := out.Close(); err != nil {
				return err
			}
			if err := os.Chmod(target, perm); err != nil {
				return err
			}
		default:
			return fmt.Errorf("backup: unsupported tar entry %q", hdr.Name)
		}
	}

	if st, err := os.Stat(filepath.Join(dest, "factory.yaml")); err != nil || st.IsDir() {
		return fmt.Errorf("backup: restored tree is missing factory.yaml")
	}
	if st, err := os.Stat(filepath.Join(dest, "state", "factory.db")); err != nil || st.IsDir() {
		return fmt.Errorf("backup: restored tree is missing state/factory.db")
	}
	return nil
}

type onlineBackuper interface {
	NewBackup(dstURI string) (*sqlite.Backup, error)
}

func snapshotSQLite(ctx context.Context, src, dst string) error {
	db, err := sql.Open("sqlite", src)
	if err != nil {
		return fmt.Errorf("backup: open sqlite: %w", err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err := db.ExecContext(ctx, `PRAGMA busy_timeout=5000`); err != nil {
		return fmt.Errorf("backup: busy_timeout: %w", err)
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()

	return conn.Raw(func(dc any) error {
		bkSrc, ok := dc.(onlineBackuper)
		if !ok {
			return errors.New("backup: sqlite driver does not support online backup")
		}
		bk, err := bkSrc.NewBackup(dst)
		if err != nil {
			return fmt.Errorf("backup: start sqlite backup: %w", err)
		}
		defer bk.Finish()
		for {
			more, stepErr := bk.Step(-1)
			if stepErr != nil {
				return fmt.Errorf("backup: sqlite step: %w", stepErr)
			}
			if !more {
				return nil
			}
		}
	})
}

func writeArchive(archivePath, root, snapDB, project string, created time.Time) (err error) {
	if err := os.MkdirAll(filepath.Dir(archivePath), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(archivePath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	// Always close the tar, gzip, and file, including the mid-write error path,
	// so a failed snapshot cannot leave a truncated gzip that a later ls -1t
	// would upload. Snapshot removes archivePath when this returns an error.
	defer func() {
		if cerr := f.Close(); err == nil {
			err = cerr
		}
	}()
	gz := gzip.NewWriter(f)
	defer func() {
		if cerr := gz.Close(); err == nil {
			err = cerr
		}
	}()
	tw := tar.NewWriter(gz)
	defer func() {
		if cerr := tw.Close(); err == nil {
			err = cerr
		}
	}()

	manifest := fmt.Sprintf("project: %s\ncreated_at: %s\nincludes:\n  - factory.yaml\n  - docker-compose.yml\n  - README.md\n  - .devcontainer\n  - state/factory.db\n  - state/artifacts\nexcludes:\n  - .env\n  - state workspaces\n", project, created.Format(time.RFC3339))
	if err := writeBytes(tw, "backup-manifest.yaml", []byte(manifest), created); err != nil {
		return err
	}
	if err := addFile(tw, root, "factory.yaml", created); err != nil {
		return err
	}
	for _, name := range []string{"docker-compose.yml", "README.md"} {
		if err := addFileOptional(tw, root, name, created); err != nil {
			return err
		}
	}
	if err := addTreeOptional(tw, root, ".devcontainer", created); err != nil {
		return err
	}
	if err := writeFile(tw, "state/factory.db", snapDB, created); err != nil {
		return err
	}
	if err := addTreeOptional(tw, root, "state/artifacts", created); err != nil {
		return err
	}
	return nil
}

func addFile(tw *tar.Writer, root, rel string, mod time.Time) error {
	path := filepath.Join(root, filepath.FromSlash(rel))
	st, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("backup: %s: %w", rel, err)
	}
	if st.IsDir() {
		return fmt.Errorf("backup: %s is a directory", rel)
	}
	return writeFile(tw, rel, path, mod)
}

func addFileOptional(tw *tar.Writer, root, rel string, mod time.Time) error {
	path := filepath.Join(root, filepath.FromSlash(rel))
	if _, err := os.Stat(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	return addFile(tw, root, rel, mod)
}

func addTreeOptional(tw *tar.Writer, root, rel string, mod time.Time) error {
	base := filepath.Join(root, filepath.FromSlash(rel))
	info, err := os.Stat(base)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if !info.IsDir() {
		return nil
	}
	return filepath.WalkDir(base, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		relPath, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		name := filepath.ToSlash(relPath)
		if isSecretPath(name) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			hdr := &tar.Header{
				Name:     name + "/",
				Typeflag: tar.TypeDir,
				Mode:     archiveDirMode(name),
				ModTime:  mod,
			}
			return tw.WriteHeader(hdr)
		}
		if !d.Type().IsRegular() {
			return nil
		}
		return writeFile(tw, name, path, mod)
	})
}

func writeFile(tw *tar.Writer, name, path string, mod time.Time) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return writeBytes(tw, name, data, mod)
}

func writeBytes(tw *tar.Writer, name string, data []byte, mod time.Time) error {
	hdr := &tar.Header{
		Name:     filepath.ToSlash(name),
		Typeflag: tar.TypeReg,
		Mode:     archiveFileMode(name),
		Size:     int64(len(data)),
		ModTime:  mod,
	}
	if err := tw.WriteHeader(hdr); err != nil {
		return err
	}
	_, err := tw.Write(data)
	return err
}

// archiveFileMode keeps the database and artifact bodies owner-readable only.
// The archive itself is 0600; a restore must not widen those files to 0644.
func archiveFileMode(name string) int64 {
	if isPrivateArchivePath(name) {
		return 0o600
	}
	return 0o644
}

func archiveDirMode(name string) int64 {
	if isPrivateArchivePath(name) || isPrivateArchivePath(strings.TrimSuffix(name, "/")) {
		return 0o700
	}
	return 0o755
}

func restoreFileMode(name string) os.FileMode {
	return os.FileMode(archiveFileMode(name))
}

func isPrivateArchivePath(name string) bool {
	name = filepath.ToSlash(name)
	if name == "state/factory.db" {
		return true
	}
	return name == "state/artifacts" || strings.HasPrefix(name, "state/artifacts/")
}

func pruneArchives(outDir, project string, cutoff time.Time) error {
	prefix := archivePrefix + project + "-"
	entries, err := os.ReadDir(outDir)
	if err != nil {
		return err
	}
	for _, ent := range entries {
		name := ent.Name()
		if ent.IsDir() || !strings.HasPrefix(name, prefix) || !strings.HasSuffix(name, ".tar.gz") {
			continue
		}
		stamp := strings.TrimSuffix(strings.TrimPrefix(name, prefix), ".tar.gz")
		when, err := time.Parse("20060102T150405Z", stamp)
		if err != nil {
			continue
		}
		if when.Before(cutoff) {
			if err := os.Remove(filepath.Join(outDir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
	}
	return nil
}

func sanitizeProject(name string) string {
	name = strings.TrimSpace(name)
	var b strings.Builder
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			b.WriteRune(r)
		}
	}
	return b.String()
}

func isSecretPath(name string) bool {
	base := filepath.Base(filepath.FromSlash(name))
	return base == ".env" || strings.HasPrefix(base, ".env.")
}
