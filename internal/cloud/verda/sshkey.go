package verda

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"fmt"
)

// sshKey returns the id of an SSH key for the VMs. Verda creates none without a key, but nobody has to sign in. So the fleet makes a key of which
// nobody has the private half, and all its controllers use the same. Two that start at once may make two, which does no harm.
func (v *Verda) sshKey(ctx context.Context) (string, error) {
	v.keyMu.Lock()
	defer v.keyMu.Unlock()
	if v.keyID != "" {
		return v.keyID, nil
	}
	all, err := v.api.sshKeys(ctx)
	if err != nil {
		return "", err
	}
	name := "runner-fleet-" + v.settings.Fleet
	for _, k := range all {
		if k.Name == name && k.ID != "" {
			v.keyID = k.ID
			return v.keyID, nil
		}
	}
	public, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return "", err
	}
	id, err := v.api.addSSHKey(ctx, name, authorized(public)+" "+name)
	if err != nil {
		return "", fmt.Errorf("add %s: %w", name, err)
	}
	v.log.Info("an SSH key without a private half was added, because Verda wants one", "name", name, "id", id)
	v.keyID = id
	return id, nil
}

// forgetSSHKey is for an order that was refused: somebody may have removed the key.
func (v *Verda) forgetSSHKey() {
	v.keyMu.Lock()
	defer v.keyMu.Unlock()
	v.keyID = ""
}

// authorized writes a key as in the file authorized_keys: the kind and the key, each after its length.
func authorized(key ed25519.PublicKey) string {
	const kind = "ssh-ed25519"
	var b []byte
	for _, part := range [][]byte{[]byte(kind), key} {
		b = binary.BigEndian.AppendUint32(b, uint32(len(part))) //nolint:gosec // both are short
		b = append(b, part...)
	}
	return kind + " " + base64.StdEncoding.EncodeToString(b)
}
