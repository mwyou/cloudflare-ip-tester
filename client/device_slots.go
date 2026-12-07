package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

func deviceGroup(protocol tunnelProtocol) int {
	if protocol == wireGuard {
		return 0
	}
	return 1
}

func slotPrefix(protocol tunnelProtocol) string {
	if protocol == wireGuard {
		return "wg-"
	}
	return "masque-"
}

func (s *deviceStore) forSlot(protocol tunnelProtocol, slot int) *deviceStore {
	if s == nil || slot < 1 {
		return nil
	}
	base := s.forProtocol(protocol)
	if slot == 1 {
		return base
	}
	selected := *base
	selected.path = filepath.Join(filepath.Dir(s.path), "devices", slotPrefix(protocol)+strconv.Itoa(slot), filepath.Base(base.path))
	return &selected
}

func (s *deviceStore) slots(protocol tunnelProtocol) ([]int, error) {
	if s == nil {
		return nil, nil
	}
	ids := []int{1}
	entries, err := os.ReadDir(filepath.Join(filepath.Dir(s.path), "devices"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	for _, entry := range entries {
		suffix, ok := strings.CutPrefix(entry.Name(), slotPrefix(protocol))
		if n, err := strconv.Atoi(suffix); ok && entry.IsDir() && err == nil && n > 1 && strconv.Itoa(n) == suffix {
			ids = append(ids, n)
		}
	}
	visible := ids[:0]
	for _, id := range ids {
		removed, err := s.forSlot(protocol, id).slotRemoved()
		if err != nil {
			return nil, err
		}
		if !removed {
			visible = append(visible, id)
		}
	}
	slices.Sort(visible)
	return visible, nil
}

// Allocate the lowest free number. Mkdir claims a new directory, while an
// existing, deleted number is reopened under its original lock.
func (s *deviceStore) newSlot(protocol tunnelProtocol) (int, error) {
	root := filepath.Join(filepath.Dir(s.path), "devices")
	if err := os.MkdirAll(root, 0700); err != nil {
		return 0, err
	}
	ids, err := s.slots(protocol)
	if err != nil {
		return 0, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	for slot := 1; slot > 0; slot++ {
		if _, inUse := slices.BinarySearch(ids, slot); inUse {
			continue
		}
		selected := s.forSlot(protocol, slot)
		if slot > 1 {
			err := os.Mkdir(filepath.Dir(selected.path), 0700)
			if err == nil {
				return slot, nil
			}
			if !errors.Is(err, os.ErrExist) {
				return 0, err
			}
		}
		reused, err := selected.reopenSlot(ctx)
		if err != nil {
			return 0, err
		}
		if reused {
			return slot, nil
		}
	}
	return 0, fmt.Errorf("设备编号已用尽")
}

func (s *deviceStore) reopenSlot(ctx context.Context) (bool, error) {
	lock, err := s.lock(ctx)
	if err != nil {
		return false, err
	}
	defer lock.Close()
	if removed, err := s.slotRemoved(); !removed || err != nil {
		return false, err
	}
	// Publish the new, empty generation atomically. This file contains only
	// a random nonce. Device credentials are created by the register button.
	marker := s.path + ".removed"
	if err := saveFile(marker, []byte(rand.Text())); err != nil {
		return false, err
	}
	if err := os.Rename(marker, s.path+".slot"); err != nil {
		return false, err
	}
	return true, nil
}

func (s *deviceStore) selectedSlot(protocol tunnelProtocol, ids []int) int {
	if len(ids) == 0 {
		return 0
	}
	if s != nil {
		data, _ := os.ReadFile(filepath.Join(filepath.Dir(s.path), slotPrefix(protocol)+"selected.txt"))
		if id, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil && slices.Contains(ids, id) {
			return id
		}
	}
	return ids[0]
}

func (s *deviceStore) saveSlot(protocol tunnelProtocol, id int) error {
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	return saveFile(filepath.Join(dir, slotPrefix(protocol)+"selected.txt"), []byte(strconv.Itoa(id)))
}
