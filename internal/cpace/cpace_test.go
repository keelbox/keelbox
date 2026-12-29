package cpace

import (
	"bytes"
	"crypto/ecdh"
	"crypto/sha512"
	"encoding/hex"
	"io"
	"testing"
)

func unhex(s string) []byte {
	b, err := hex.DecodeString(s)
	if err != nil {
		panic(err)
	}
	return b
}

func check(t *testing.T, got []byte, want string) {
	t.Helper()
	if !bytes.Equal(got, unhex(want)) {
		t.Fatalf("got %x, want %s", got, want)
	}
}

// draft-irtf-cfrg-cpace-21, A.1 and A.3.5
func TestLengthValue(t *testing.T) {
	check(t, lv(nil), "00")
	check(t, lv([]byte("1234")), "0431323334")
	check(t, lv([]byte("1234"), []byte("5"), nil, []byte("678")), "043132333401350003363738")
	var data [128]byte
	for i := range data {
		data[i] = byte(i)
	}
	for n, prefix := range map[int]string{127: "7f", 128: "8001"} {
		check(t, lv(data[:n]), prefix+hex.EncodeToString(data[:n]))
	}
	check(t, lv([]byte("123"), []byte("PartyA"), []byte("234"), []byte("PartyB")), "03313233065061727479410332333406506172747942")
	check(t, lv([]byte("3456"), []byte("PartyA"), []byte("2345"), []byte("PartyB")), "043334353606506172747941043233343506506172747942")
}

func scalar(t *testing.T, s string) *ecdh.PrivateKey {
	t.Helper()
	key, err := ecdh.X25519().NewPrivateKey(unhex(s))
	if err != nil {
		t.Fatal(err)
	}
	return key
}

// B.1.1 through B.1.9. Symmetric mode and optional session outputs
// are checked here only. The wire protocol always supplies a session ID.
func TestX25519SHA512(t *testing.T) {
	prs := []byte("Password")
	ci := lv([]byte("A_initiator"), []byte("B_responder"))
	sid := unhex("7e4b4791d6a8ef019b936c79fb7f2c57")
	s := generatorString(prs, ci, sid)
	check(t, s, "0843506163653235350850617373776f72646d"+hex.EncodeToString(make([]byte, 109))+"180b415f696e69746961746f720b425f726573706f6e646572107e4b4791d6a8ef019b936c79fb7f2c57")
	h := sha512.Sum512(s)
	check(t, h[:32], "03998087bdb1a2617bbe25ef5a7c18cd4f84f902328701790958755ee4aed1d3")
	h[31] &= 127
	check(t, h[:32], "03998087bdb1a2617bbe25ef5a7c18cd4f84f902328701790958755ee4aed153")
	g := calculateGenerator(prs, ci, sid)
	check(t, g, "d04bf6d41f6a289632a2e929fa29bebd51092512a7829fdde7d314b62f05a73f")
	a := scalar(t, "21b4f4bd9e64ed355c3eb676a28ebedaf6d8f17bdc365995b319097153044080")
	b := scalar(t, "848b0779ff415f0af4ea14df9dd1d3c29ac41d836c7808896c4eba19c51ac40a")
	ya, _ := multiply(a, g)
	yb, _ := multiply(b, g)
	check(t, ya, "1d13c89278cdadd826f6d8d7f887701430f8380ddc17611cdd6dc989ce0c9f32")
	check(t, yb, "248cccf6d5cdc3646f0ad593f9e6cef4e69d4945f8372e623512ecea32185623")
	ka, _ := multiply(a, yb)
	kb, _ := multiply(b, ya)
	for _, k := range [][]byte{ka, kb} {
		check(t, k, "5b067effbdc0b2a0e1d907b21ebb25cfedb96a852179a847c37e43ee71322c6b")
	}
	ma, mb := lv(ya, []byte("ADa")), lv(yb, []byte("ADb"))
	isk := intermediate(sid, ka, ma, mb)
	check(t, isk[:], "6e19b875f7a561d6b3ca3dbb9ef42ac55de3e717881018204b8922b4d5e53bb2aa82c300bea7b65d2b671da71922ddf6472301b79bc270adfa8bf413285f2263")
	ir := append(ma, mb...)
	oc := append(append([]byte("oc"), mb...), ma...)
	sym := sha512.Sum512(append(lv([]byte("CPace255_ISK"), sid, kb), oc...))
	check(t, sym[:], "eef745e2f6e7ae2b1a1e53da340e777167a07fe150436648c51fb199c11f3cbabfc683a2b48e1af5881940dc398d375c95e6b4ae9948a45b8770de0656382be4")
	for transcript, want := range map[string]string{
		string(ir): "cbc73f62589bbc96ab6a95ec2363df621e93bc3b0cea83ba6b9571d005fa8f5d2d08f7165622777fa484c02a9e6b20a84ee2dbebae8c53be757dcfc0eebdeb5f",
		string(oc): "3a504e9c7f1f7fa7314861e2c487d13f28566f3043f0ca760d22c4911aca0dd8b1f12a7ad0862eb92d08a76120140412ae6b8322e99d75cf1d20d8cfde2b40fe",
	} {
		out := sha512.Sum512([]byte("CPaceSidOutput" + transcript))
		check(t, out[:], want)
	}
}

// Independent Python calculation from draft-21 §10.4, using the B.1
// public shares, shared point and session ID with keelbox's role names.
//
//	from hashlib import sha512
//	import hmac
//	sid = bytes.fromhex("7e4b4791d6a8ef019b936c79fb7f2c57")
//	K = bytes.fromhex("5b067effbdc0b2a0e1d907b21ebb25cfedb96a852179a847c37e43ee71322c6b")
//	Ya = bytes.fromhex("1d13c89278cdadd826f6d8d7f887701430f8380ddc17611cdd6dc989ce0c9f32")
//	Yb = bytes.fromhex("248cccf6d5cdc3646f0ad593f9e6cef4e69d4945f8372e623512ecea32185623")
//	def lv(x): return bytes([len(x)]) + x  # all inputs shorter than 128
//	a, b = lv(Ya) + lv(b"join"), lv(Yb) + lv(b"invite")
//	isk = sha512(lv(b"CPace255_ISK") + lv(sid) + lv(K) + a + b).digest()
//	key = sha512(b"CPaceMac" + sid + isk).digest()
//	print(key.hex(), *(hmac.digest(key, m, sha512).hex() for m in (a, b)), sep="\n")
func TestConfirmationVector(t *testing.T) {
	sid := unhex("7e4b4791d6a8ef019b936c79fb7f2c57")
	k := unhex("5b067effbdc0b2a0e1d907b21ebb25cfedb96a852179a847c37e43ee71322c6b")
	a := unhex("1d13c89278cdadd826f6d8d7f887701430f8380ddc17611cdd6dc989ce0c9f32")
	b := unhex("248cccf6d5cdc3646f0ad593f9e6cef4e69d4945f8372e623512ecea32185623")
	key, ta, tb := confirmations(sid, k, a, b)
	check(t, key, "e76b1971443b2c0235f3c0ecd3b0828a8b6d746e9a63abfdaa777b4feac55520c6d4988abc3e2fe66bed224e91c78e1563d6ba8203d9b403de248b50e4c66100")
	check(t, ta, "7225187149941ea57dd1ec493cbe5b7df956d8bae4857c7a8d3a8c0715932bd9b0459af2c3e671312ae8336be373bdca7bd5a92731f45864e645d246278dc19d")
	check(t, tb, "a178826179ee28a9c07209f1ca3e85b7296d804e0b8809bbc24188c633a9114a31a2c77ed2b95f47f7311d98e9cb7632d1da29a131cd519ad514cb24bbdba5f9")
}

// B.1.10 includes non-canonical inputs that should succeed as well.
func TestLowOrder(t *testing.T) {
	key := scalar(t, "af46e36bf0527c9d3b16154b82465edd62144c0ac1fc5a18506a2244ba449aff")
	for i, v := range []struct{ u, q string }{
		{"0000000000000000000000000000000000000000000000000000000000000000", ""},
		{"0100000000000000000000000000000000000000000000000000000000000000", ""},
		{"ecffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff7f", ""},
		{"e0eb7a7c3b41b8ae1656e3faf19fc46ada098deb9c32b1fd866205165f49b800", ""},
		{"5f9c95bca3508c24b1d0b1559c83ef5b04445cc4581c8e86d8224eddd09f1157", ""},
		{"edffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff7f", ""},
		{"daffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff", "d8e2c776bbacd510d09fd9278b7edcd25fc5ae9adfba3b6e040e8d3b71b21806"},
		{"eeffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff7f", ""},
		{"dbffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff", "c85c655ebe8be44ba9c0ffde69f2fe10194458d137f09bbff725ce58803cdb38"},
		{"d9ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff", "db64dafa9b8fdd136914e61461935fe92aa372cb056314e1231bc4ec12417456"},
		{"cdeb7a7c3b41b8ae1656e3faf19fc46ada098deb9c32b1fd866205165f49b880", "e062dcd5376d58297be2618c7498f55baa07d7e03184e8aada20bca28888bf7a"},
		{"4c9c95bca3508c24b1d0b1559c83ef5b04445cc4581c8e86d8224eddd09f11d7", "993c6ad11c4c29da9a56f7691fd0ff8d732e49de6250b6c2e80003ff4629a175"},
	} {
		got, err := multiply(key, unhex(v.u))
		if v.q != "" {
			check(t, got, v.q)
			continue
		}
		if err == nil || got != nil {
			t.Fatalf("accepted low order u%x", i)
		}
		var w bytes.Buffer
		rw := struct {
			io.Reader
			io.Writer
		}{bytes.NewReader(unhex(v.u)), &w}
		if _, err := Respond(rw, "ABC123", nil, nil); err == nil || w.Len() != 0 {
			t.Errorf("responder accepted u%x", i)
		}
		rw.Reader = bytes.NewReader(unhex(v.u))
		if err := Initiate(rw, "ABC123", nil, nil); err == nil || w.Len() != 32 {
			t.Errorf("initiator accepted u%x", i)
		}
	}
}

func FuzzExchange(f *testing.F) {
	f.Add(make([]byte, 32))
	f.Add(bytes.Repeat([]byte{1}, 96))
	f.Add([]byte("bad"))
	f.Fuzz(func(t *testing.T, b []byte) {
		var out bytes.Buffer
		rw := struct {
			io.Reader
			io.Writer
		}{bytes.NewReader(b), &out}
		spent, err := Respond(rw, "ABC123", nil, nil)
		if spent != (len(b) >= 32) || err == nil || out.Len() > 96 {
			t.Fatal("unexpected confirmation")
		}
		out.Reset()
		rw.Reader = bytes.NewReader(b)
		if err := Initiate(rw, "ABC123", nil, nil); err == nil || out.Len() != 32 {
			t.Fatal("released tag")
		}
	})
}
