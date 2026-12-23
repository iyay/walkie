package delivery

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"walkie/internal/statedir"
)

// scheduledKeep is how long the id of a finished message stays. WhatsApp takes a schedule up to
// 14 days ahead, so a day more covers every event about the message that can still come again.
const scheduledKeep = 15 * 24 * time.Hour

// scheduledDir is the folder of the state folder that holds these messages, one file each.
const scheduledDir = "scheduled"

// ScheduledMessage is a message the user scheduled on WhatsApp. It waits on disk until WhatsApp
// posts it.
type ScheduledMessage struct {
	Chat string `json:"chat"`
	ID   string `json:"id"`
	// RevealID is the name WhatsApp gives the message when it says that it was posted.
	RevealID string `json:"reveal_id,omitempty"`
	// Written is when the user wrote it, and Due is when WhatsApp posts it, both in Unix seconds.
	Written int64 `json:"written,omitempty"`
	Due     int64 `json:"due,omitempty"`
	// Message is the opened WhatsApp message, as protobuf bytes.
	Message []byte `json:"message,omitempty"`
	// Finished is when the message was handed over, taken back or given up. Then only its id is
	// left, so an event that comes twice cannot bring it back. It is 0 while the message waits.
	Finished int64 `json:"finished,omitempty"`
}

// scheduledPath names the file by a hash, so no chat or message id can point outside the folder.
func scheduledPath(dir, chat, id string) string {
	return filepath.Join(dir, scheduledDir, fmt.Sprintf("%x.json", sha256.Sum256([]byte(chat+"\n"+id))))
}

// HoldScheduled saves a message until its time. fresh is false when this id was saved before,
// finished or not, and then nothing changes.
func HoldScheduled(dir string, m ScheduledMessage) (fresh bool, err error) {
	path := scheduledPath(dir, m.Chat, m.ID)
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return false, err
	}
	return true, saveScheduled(path, m)
}

// FinishScheduled drops the words of a message and keeps its id. When the id cannot be saved,
// the file goes, since a message that still waits would be handed over again and again.
func FinishScheduled(dir string, m ScheduledMessage, now time.Time) error {
	path := scheduledPath(dir, m.Chat, m.ID)
	err := saveScheduled(path, ScheduledMessage{Chat: m.Chat, ID: m.ID, Finished: now.Unix()})
	if err != nil {
		return errors.Join(err, os.Remove(path))
	}
	return nil
}

func saveScheduled(path string, m ScheduledMessage) error {
	data, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return statedir.WriteFileSynced(path, data)
}

// HeldScheduled reads every message that still waits. It also removes the ids that are old
// enough, and moves a damaged file aside, so that file is reported once and stops no other.
func HeldScheduled(dir string, now time.Time) []ScheduledMessage {
	names, err := ItemFiles(filepath.Join(dir, scheduledDir))
	if err != nil {
		fmt.Fprintln(os.Stderr, "walkie: scheduled messages:", err)
		return nil
	}
	var held []ScheduledMessage
	for _, name := range names {
		path := filepath.Join(dir, scheduledDir, name)
		data, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "walkie: scheduled message:", err)
			continue
		}
		var m ScheduledMessage
		err = json.Unmarshal(data, &m)
		if err == nil && path != scheduledPath(dir, m.Chat, m.ID) {
			// Its end would be saved under another name, and this file would wait forever.
			err = errors.New("its name does not fit the message in it")
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "walkie: a scheduled message is damaged and is set aside:", err)
			if err := os.Rename(path, path+".bad"); err != nil {
				fmt.Fprintln(os.Stderr, "walkie: scheduled message:", err)
			}
			continue
		}
		if m.Finished == 0 {
			held = append(held, m)
		} else if now.Sub(time.Unix(m.Finished, 0)) > scheduledKeep {
			// The id is only a guard against repeats. One that stays does no harm.
			_ = os.Remove(path)
		}
	}
	return held
}

// ForgetScheduled removes every held message. It is for a logout: from then on WhatsApp cannot
// tell this device that the user took a message back.
func ForgetScheduled(dir string) error { return os.RemoveAll(filepath.Join(dir, scheduledDir)) }
