package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"gatehouse/internal/hub"
)

func backup(ctx context.Context, args []string) error {
	fs := flags("backup", " [FILE]", "Saves a team's board (made with gatehouse serve) in one file, also while it runs. Use - as FILE to write to the output.\nThe file holds the key that signs approvals, so keep it as safe as the server.")
	words, err := parse(fs, args)
	if err != nil {
		return err
	}
	name := "gatehouse-backup-" + time.Now().Format("2006-01-02-1504") + ".tar.gz"
	if len(words) > 0 {
		name = words[0]
	}
	home, err := homeFor("serve")
	if err != nil {
		return err
	}
	dir := filepath.Join(home, "hub")
	if _, err := os.Stat(dir); err != nil {
		return fmt.Errorf("there is no team board in %s. Set GATEHOUSE_HOME if it is somewhere else", home)
	}
	if name == "-" {
		_, err := hub.Backup(ctx, dir, os.Stdout)
		return err
	}
	if _, err := os.Stat(name); err == nil {
		return fmt.Errorf("%s is already there. Choose another name", name)
	}
	f, err := os.CreateTemp(filepath.Dir(name), ".gatehouse-backup-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	info, err := hub.Backup(ctx, dir, f)
	if err := errors.Join(err, f.Sync(), f.Close()); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), name); err != nil {
		return err
	}
	fmt.Printf("Saved the board in %s (%.1f MB before packing). Keep it as safe as the server: it holds the key that signs approvals.\n", name, float64(info.Bytes)/1e6)
	return nil
}

func restore(ctx context.Context, args []string) error {
	fs := flags("restore", " FILE", "Puts a team's board back from a file made by gatehouse backup. The board must not exist yet and must not be running.")
	words, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(words) != 1 {
		return errors.New("say which file: gatehouse restore FILE")
	}
	f, err := os.Open(words[0])
	if err != nil {
		return err
	}
	defer f.Close()
	home, err := homeFor("serve")
	if err != nil {
		return err
	}
	if err := ask(home, request{Op: "status"}, asker{}, nil); !errors.Is(err, errNotRunning) {
		return errors.New("the board is running. Stop it first")
	}
	info, err := hub.Restore(ctx, f, filepath.Join(home, "hub"))
	if err != nil {
		return err
	}
	fmt.Printf("Put the board of %s back in %s. Start it with gatehouse serve. Everyone has to sign in again, and connected computers send what is missing.\n", info.Made.Local().Format("2 January 2006 15:04"), home)
	return nil
}
