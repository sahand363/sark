package store

import (
	"database/sql"
	"errors"
	"strings"
)

// Devices are the user's own computers that connect to the panel over the
// device relay (/api/devices/ws): the Chrome extension today ("chrome"), a
// folder helper ("node") later. Each one gets its own random token at
// pairing; only its SHA-256 is stored.

const devicesSchema = `
CREATE TABLE IF NOT EXISTS devices (
  id INTEGER PRIMARY KEY, name TEXT NOT NULL, kind TEXT NOT NULL,
  token_hash TEXT NOT NULL UNIQUE, capabilities TEXT NOT NULL DEFAULT '',
  version TEXT NOT NULL DEFAULT '', ask_first INTEGER NOT NULL DEFAULT 1,
  created INTEGER NOT NULL, last_seen INTEGER NOT NULL DEFAULT 0);
`

// Device is a paired computer.
type Device struct {
	ID           int64    `json:"id"`
	Name         string   `json:"name"`
	Kind         string   `json:"kind"` // chrome | node
	Capabilities []string `json:"capabilities"`
	Version      string   `json:"version"`
	AskFirst     bool     `json:"ask_first"` // ask on the device before the first use in each chat
	Created      int64    `json:"created"`
	LastSeen     int64    `json:"last_seen"`
	TokenHash    string   `json:"-"`
}

func (s *Store) initDevices() error {
	_, err := s.db.Exec(devicesSchema)
	return err
}

const deviceCols = `id,name,kind,token_hash,capabilities,version,ask_first,created,last_seen`

func scanDevice(sc interface{ Scan(...any) error }) (Device, error) {
	var d Device
	var caps string
	var ask int
	err := sc.Scan(&d.ID, &d.Name, &d.Kind, &d.TokenHash, &caps, &d.Version, &ask, &d.Created, &d.LastSeen)
	d.AskFirst = ask != 0
	d.Capabilities = []string{}
	for _, c := range strings.Split(caps, ",") {
		if c = strings.TrimSpace(c); c != "" {
			d.Capabilities = append(d.Capabilities, c)
		}
	}
	return d, err
}

// AddDevice stores a newly paired device.
func (s *Store) AddDevice(d *Device) error {
	d.Created = now()
	d.LastSeen = d.Created
	r, err := s.db.Exec(`INSERT INTO devices(name,kind,token_hash,capabilities,version,ask_first,created,last_seen) VALUES(?,?,?,?,?,?,?,?)`,
		d.Name, d.Kind, d.TokenHash, strings.Join(d.Capabilities, ","), d.Version, boolInt(d.AskFirst), d.Created, d.LastSeen)
	if err != nil {
		return err
	}
	d.ID, err = r.LastInsertId()
	return err
}

// ListDevices returns all paired devices, oldest first.
func (s *Store) ListDevices() ([]Device, error) {
	rows, err := s.db.Query(`SELECT ` + deviceCols + ` FROM devices ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Device{}
	for rows.Next() {
		d, err := scanDevice(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// GetDevice returns one device.
func (s *Store) GetDevice(id int64) (Device, error) {
	d, err := scanDevice(s.db.QueryRow(`SELECT `+deviceCols+` FROM devices WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return d, ErrNotFound
	}
	return d, err
}

// DeviceByTokenHash finds the device a token belongs to.
func (s *Store) DeviceByTokenHash(hash string) (Device, error) {
	d, err := scanDevice(s.db.QueryRow(`SELECT `+deviceCols+` FROM devices WHERE token_hash=?`, hash))
	if errors.Is(err, sql.ErrNoRows) {
		return d, ErrNotFound
	}
	return d, err
}

// UpdateDevice saves the user-editable fields (name, ask_first).
func (s *Store) UpdateDevice(d Device) error {
	_, err := s.db.Exec(`UPDATE devices SET name=?, ask_first=? WHERE id=?`, d.Name, boolInt(d.AskFirst), d.ID)
	return err
}

// TouchDevice records that the device is connected (and what it reported).
func (s *Store) TouchDevice(id int64, version string, caps []string) error {
	if version == "" && caps == nil {
		_, err := s.db.Exec(`UPDATE devices SET last_seen=? WHERE id=?`, now(), id)
		return err
	}
	_, err := s.db.Exec(`UPDATE devices SET last_seen=?, version=?, capabilities=? WHERE id=?`, now(), version, strings.Join(caps, ","), id)
	return err
}

// DeleteDevice revokes a device: its token stops working at once.
func (s *Store) DeleteDevice(id int64) error {
	_, err := s.db.Exec(`DELETE FROM devices WHERE id=?`, id)
	return err
}
