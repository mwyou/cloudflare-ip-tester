package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type deviceStore struct {
	path     string
	api      registrationAPI
	protocol tunnelProtocol
}

func (store *deviceStore) forProtocol(protocol tunnelProtocol) *deviceStore {
	if store == nil || protocol == wireGuard {
		return store
	}
	selected := *store
	selected.protocol = protocol
	selected.path = filepath.Join(filepath.Dir(store.path), "device-masque.bin")
	return &selected
}

// Reused empty numbers have their own generation. An old window must never
// register or delete the next device that receives the same number.
type deviceRevision [sha256.Size]byte

func (store *deviceStore) readRecord() ([]byte, deviceRevision, error) {
	data, err := os.ReadFile(store.path)
	if errors.Is(err, os.ErrNotExist) {
		generation, err := os.ReadFile(store.path + ".slot")
		if errors.Is(err, os.ErrNotExist) {
			return nil, deviceRevision{}, nil
		}
		if err != nil {
			return nil, deviceRevision{}, err
		}
		return nil, sha256.Sum256(generation), nil
	}
	if err != nil {
		return nil, deviceRevision{}, err
	}
	return data, sha256.Sum256(data), nil
}

func (store *deviceStore) loadRecord() (*deviceState, deviceRevision, error) {
	data, revision, err := store.readRecord()
	if data == nil || err != nil {
		return nil, revision, err
	}
	plain, err := deviceData(data, false)
	if err != nil {
		return nil, revision, fmt.Errorf("无法用当前 Windows 账户解密 %s：%w", store.path, err)
	}
	defer clear(plain)
	var state deviceState
	if err := json.Unmarshal(plain, &state); err != nil {
		return nil, revision, fmt.Errorf("无法读取本机设备记录 %s", store.path)
	}
	if _, err := state.publicKey(); err != nil {
		return nil, revision, err
	}
	if (store.protocol == wireGuard) != (state.MasquePrivate == "") {
		return nil, revision, errors.New("设备记录与所选协议不匹配")
	}
	return &state, revision, nil
}

func (store *deviceStore) load() (*deviceState, error) {
	state, _, err := store.loadRecord()
	return state, err
}

func (store *deviceStore) save(state *deviceState) error {
	plain, err := json.Marshal(state)
	if err != nil {
		return err
	}
	defer clear(plain)
	data, err := deviceData(plain, true)
	if err != nil {
		return fmt.Errorf("加密本机设备记录失败：%w", err)
	}
	return saveFile(store.path, data)
}

func (store *deviceStore) ensure(ctx context.Context, acceptedAt time.Time, expected *deviceRevision) (*profile, error) {
	lock, err := store.lock(ctx)
	if err != nil {
		return nil, err
	}
	defer lock.Close()
	state, current, err := store.loadRecord()
	if err != nil {
		return nil, err
	}
	if expected != nil && current != *expected {
		return nil, errDeviceChanged
	}
	if state == nil {
		removed, err := store.slotRemoved()
		if err != nil {
			return nil, err
		}
		if removed {
			return nil, errDeviceChanged
		}
		state, err = newDeviceState()
		if err != nil {
			return nil, err
		}
		if store.protocol != wireGuard {
			state.MasquePrivate, err = newMasqueKey()
			if err != nil {
				return nil, err
			}
			state.NeedsEnroll = true
		}
		// Persist the key before sending anything. An interrupted request is
		// retried with the same identity on the next user-initiated run.
		if err := store.save(state); err != nil {
			return nil, err
		}
	}
	if state.Config != nil && !state.NeedsEnable && !state.NeedsEnroll {
		return state.profile(store.protocol)
	}
	pub, err := state.publicKey()
	if err != nil {
		return nil, err
	}
	if state.ID == "" {
		reply, err := store.api.register(ctx, pub, acceptedAt)
		if err != nil {
			return nil, err
		}
		if state.NeedsEnroll {
			// The bootstrap response belongs to the temporary WireGuard key.
			// Keep its device credentials and wait for the MASQUE peer.
			reply.Config = nil
		}
		if err := store.remember(state, reply); err != nil {
			return nil, err
		}
	}
	if store.protocol != wireGuard {
		pub, err = masquePublic(state.MasquePrivate)
		if err != nil {
			return nil, err
		}
	}
	if state.NeedsEnroll {
		payload, err := json.Marshal(map[string]string{"key": pub, "key_type": "secp256r1", "tunnel_type": "masque"})
		if err != nil {
			return nil, err
		}
		reply, err := store.api.deviceRequest(ctx, state, pub, http.MethodPatch, bytes.NewReader(payload), store.protocol)
		if err != nil {
			return nil, err
		}
		state.NeedsEnroll = false
		if err := store.remember(state, reply); err != nil {
			return nil, err
		}
	}
	if state.Config == nil {
		reply, err := store.api.deviceRequest(ctx, state, pub, http.MethodGet, nil, store.protocol)
		if err != nil {
			return nil, err
		}
		if err := store.remember(state, reply); err != nil {
			return nil, err
		}
	}
	if state.NeedsEnable {
		reply, err := store.api.deviceRequest(ctx, state, pub, http.MethodPatch, strings.NewReader(`{"warp_enabled":true}`), store.protocol)
		if err != nil {
			return nil, err
		}
		if reply.WarpEnabled == nil || !*reply.WarpEnabled {
			return nil, errors.New("设备已注册，Cloudflare 尚未确认开启 WARP")
		}
		if err := store.remember(state, reply); err != nil {
			return nil, err
		}
	}
	return state.profile(store.protocol)
}

// Commit each completed server step so retries, including after a failed
// activation, continue with the same registration.
func (store *deviceStore) remember(s *deviceState, reply *deviceReply) error {
	next := *s
	next.ID = reply.ID
	if reply.Token != "" {
		next.Token = reply.Token
	}
	if reply.WarpEnabled != nil {
		next.NeedsEnable = !*reply.WarpEnabled
	}
	if reply.Config != nil {
		next.Config = reply.Config
		if _, err := next.profile(store.protocol); err != nil {
			next.Config = nil
			if next.Token == "" {
				return err
			}
		}
	}
	if (next.Config == nil || next.NeedsEnable) && next.Token == "" {
		return errors.New("Cloudflare 尚未签发完整配置或设备凭据")
	}
	if err := store.save(&next); err != nil {
		return err
	}
	*s = next
	return nil
}

var errDeviceChanged = errors.New("本机设备记录已变更，请核对当前设备后再试")

// Keep the lock file and any user files in the directory. The marker also
// covers the original device 1, which has no numbered directory of its own.
func (store *deviceStore) slotRemoved() (bool, error) {
	if _, err := os.Stat(store.path + ".removed"); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	for _, path := range []string{store.path, store.path + ".slot"} {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			return false, err
		}
	}
	return true, nil
}

// Keep a receipt for the exact ciphertext if cloud revocation succeeded but
// local cleanup is interrupted. A retry can finish with the token revoked.
func (store *deviceStore) removeSlotFiles(receipt []byte) error {
	if err := saveFile(store.path+".removed", receipt); err != nil {
		return err
	}
	for _, path := range []string{store.path + ".slot", store.path} {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

func (store *deviceStore) removeDevice(ctx context.Context, expected deviceRevision) error {
	lock, err := store.lock(ctx)
	if err != nil {
		return err
	}
	defer lock.Close()
	state, current, err := store.loadRecord()
	if current != expected {
		return errDeviceChanged
	}
	if err != nil {
		return fmt.Errorf("无法读取云端注册信息，本机记录已保留：%w", err)
	}
	if !state.hasRegistration() {
		return store.removeSlotFiles(nil)
	}
	receipt, err := os.ReadFile(store.path + ".removed")
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if !bytes.Equal(receipt, current[:]) {
		if err := store.api.deleteRegistration(ctx, state); err != nil {
			return fmt.Errorf("未收到云端注销确认，本机保留了设备记录：%w", err)
		}
	}
	if err := store.removeSlotFiles(current[:]); err != nil {
		return fmt.Errorf("Cloudflare 已确认注销，清理本机记录失败，请重试：%w", err)
	}
	return nil
}
