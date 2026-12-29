// Package cpace implements the initiator/responder exchange and explicit
// confirmation of draft-irtf-cfrg-cpace-21 for keelbox invitations only.
//
// The Elligator 2 map uses variable-time math/big, a deviation from §10.10.
// The TLS peer knows the exporter and can predict each candidate's map.
// A fresh exporter prevents averaging the same input, but any leaked bits
// would give an offline test. We judge the measured code-dependent spread
// (about 0.2 µs in 17 µs here) small against network jitter for one sample
// per charged guess or answering device and a random 15-minute code.
// Do not use this with lasting passwords or against local observers.
package cpace

import (
	"crypto/ecdh"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha512"
	"crypto/subtle"
	"encoding/binary"
	"errors"
	"io"
	"math/big"
	"slices"
)

const dsi = "CPace255"

func lv(parts ...[]byte) []byte {
	var out []byte
	for _, p := range parts {
		out = binary.AppendUvarint(out, uint64(len(p)))
		out = append(out, p...)
	}
	return out
}

func generatorString(prs, ci, sid []byte) []byte {
	prefix := lv([]byte(dsi), prs)
	padding := make([]byte, max(0, sha512.BlockSize-len(prefix)-1))
	return append(prefix, lv(padding, ci, sid)...)
}

// calculateGenerator follows §8.2 and appendix A.5. Only the u-coordinate
// is needed. X25519 itself, including rejection of zero, stays in crypto/ecdh.
func calculateGenerator(prs, ci, sid []byte) []byte {
	hash := sha512.Sum512(generatorString(prs, ci, sid))
	u := hash[:32]
	u[31] &= 127
	slices.Reverse(u)
	r := new(big.Int).SetBytes(u)
	one := big.NewInt(1)
	p := new(big.Int).Sub(new(big.Int).Lsh(one, 255), big.NewInt(19))
	a := big.NewInt(486662)

	// v = -A / (1 + 2r²). The denominator is nonzero in this field.
	v := new(big.Int).Mul(r, r)
	v.Lsh(v, 1).Add(v, one).ModInverse(v, p)
	v.Mul(v, a).Neg(v).Mod(v, p)
	// epsilon = (v³ + Av² + v)^((p-1)/2)
	e := new(big.Int).Add(v, a)
	e.Mul(e, v).Add(e, one).Mul(e, v)
	exp := new(big.Int).Sub(p, one)
	e.Exp(e, exp.Rsh(exp, 1), p)
	// x = epsilon * (v + A/2) - A/2
	half := a.Rsh(a, 1)
	v.Add(v, half).Mul(v, e).Sub(v, half).Mod(v, p)
	v.FillBytes(u)
	slices.Reverse(u)
	return u
}

func multiply(key *ecdh.PrivateKey, point []byte) ([]byte, error) {
	pub, err := ecdh.X25519().NewPublicKey(point)
	if err != nil {
		return nil, err
	}
	return key.ECDH(pub)
}

func intermediate(sid, k, a, b []byte) [sha512.Size]byte {
	return sha512.Sum512(append(lv([]byte(dsi+"_ISK"), sid, k), append(a, b...)...))
}

func tag(key, msg []byte) []byte {
	m := hmac.New(sha512.New, key)
	m.Write(msg)
	return m.Sum(nil)
}

var errConfirmation = errors.New("invitation confirmation failed")

// Initiate authenticates the inviter before releasing the joiner's tag.
// sid is unique to the TLS connection. Wait for the inviter to acknowledge
// verification before the caller sends anything about the computer.
func Initiate(rw io.ReadWriter, code string, sid, ci []byte) error {
	return exchange(rw, code, sid, ci, nil)
}

// Respond charges a guess as soon as a full initiator share arrives, before
// mapping the code or writing even part of the response.
func Respond(rw io.ReadWriter, code string, sid, ci []byte) (spent bool, err error) {
	a := make([]byte, 32)
	if _, err := io.ReadFull(rw, a); err != nil {
		return false, err
	}
	return true, exchange(rw, code, sid, ci, a)
}

func exchange(rw io.ReadWriter, code string, sid, ci, a []byte) error {
	initiator := a == nil
	key, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	our, err := multiply(key, calculateGenerator([]byte(code), ci, sid))
	if err != nil {
		return err
	}
	b, peer := our, a
	if initiator {
		if _, err := rw.Write(our); err != nil {
			return err
		}
		b = make([]byte, 32)
		if _, err := io.ReadFull(rw, b); err != nil {
			return err
		}
		a, peer = our, b
	}
	if subtle.ConstantTimeCompare(our, peer) == 1 {
		return errConfirmation
	}
	k, err := multiply(key, peer)
	if err != nil {
		return err
	}
	_, ta, tb := confirmations(sid, k, a, b)
	var got [sha512.Size]byte
	if !initiator {
		if _, err := rw.Write(append(b, tb...)); err != nil {
			return err
		}
		if _, err := io.ReadFull(rw, got[:]); err != nil || !hmac.Equal(got[:], ta) {
			return errConfirmation
		}
		_, err = rw.Write([]byte{1})
		return err
	}
	if _, err := io.ReadFull(rw, got[:]); err != nil || !hmac.Equal(got[:], tb) {
		return errConfirmation
	}
	if _, err := rw.Write(ta); err != nil {
		return err
	}
	if _, err := io.ReadFull(rw, got[:1]); err != nil || got[0] != 1 {
		return errConfirmation
	}
	return nil
}

// Explicit key confirmation from §10.4, initiator first.
func confirmations(sid, k, a, b []byte) (key, ta, tb []byte) {
	// The role identifiers are fixed associated data, implicit on the wire.
	ma, mb := lv(a, []byte("join")), lv(b, []byte("invite"))
	isk := intermediate(sid, k, ma, mb)
	macKey := sha512.Sum512(append(append([]byte("CPaceMac"), sid...), isk[:]...))
	return macKey[:], tag(macKey[:], ma), tag(macKey[:], mb)
}
