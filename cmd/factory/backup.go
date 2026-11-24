package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/Ali4mini/software-factory/internal/backup"
)

func runBackup(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("backup", flag.ContinueOnError)
	fs.SetOutput(stderr)
	root := fs.String("root", "", "project factory directory (factory.yaml, state/factory.db, and state/artifacts are archived; .env and workspaces are not)")
	project := fs.String("project", "", "project slug used in the archive name (defaults to the directory name)")
	out := fs.String("out", "", "directory for the snapshot archive")
	retain := fs.Int("retain-days", 14, "delete local archives for this project older than N days")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if strings.TrimSpace(*root) == "" || strings.TrimSpace(*out) == "" {
		return errors.New("--root and --out are required")
	}
	res, err := backup.Snapshot(context.Background(), backup.Options{
		Root:       *root,
		Project:    *project,
		OutputDir:  *out,
		RetainDays: *retain,
		Now:        time.Now().UTC(),
	})
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(stdout, "wrote %s\n", res.ArchivePath)
	_, _ = fmt.Fprintln(stdout, ".env is not included; keep secrets in the password manager")
	return nil
}

func runRestore(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("restore", flag.ContinueOnError)
	fs.SetOutput(stderr)
	archive := fs.String("archive", "", "path to a factory-backup-*.tar.gz archive")
	dest := fs.String("dest", "", "clean directory to restore into")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if strings.TrimSpace(*archive) == "" || strings.TrimSpace(*dest) == "" {
		return errors.New("--archive and --dest are required")
	}
	if err := backup.Restore(*archive, *dest); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(stdout, "restored %s to %s\n", *archive, *dest)
	_, _ = fmt.Fprintln(stdout, "place .env from the password manager before docker compose up")
	return nil
}
