package winvm

import (
	"bytes"
	"encoding/binary"
	"strings"
	"testing"
	"unicode/utf16"
)

// fakeWIM is a WIM header followed by its XML edition list, in UTF-16LE with
// a byte order mark, as wimlib and DISM write it.
func fakeWIM(t *testing.T, xmlDoc string, flags byte) []byte {
	t.Helper()
	u := utf16.Encode([]rune("\ufeff" + xmlDoc))
	x := make([]byte, 2*len(u))
	for i, c := range u {
		binary.LittleEndian.PutUint16(x[2*i:], c)
	}
	h := make([]byte, 208)
	copy(h, wimMagic)
	binary.LittleEndian.PutUint32(h[8:], 208)
	off := uint64(len(h) + 1000) // some resources first
	var size [8]byte
	binary.LittleEndian.PutUint64(size[:], uint64(len(x)))
	copy(h[72:79], size[:7])
	h[79] = flags
	binary.LittleEndian.PutUint64(h[80:], off)
	binary.LittleEndian.PutUint64(h[88:], uint64(len(x)))
	return append(append(h, make([]byte, 1000)...), x...)
}

const win11XML = `<WIM><TOTALBYTES>1</TOTALBYTES>` +
	`<IMAGE INDEX="1"><NAME>Windows 11 Home</NAME><WINDOWS><EDITIONID>Core</EDITIONID></WINDOWS></IMAGE>` +
	`<IMAGE INDEX="2"><NAME>Windows 11 Home N</NAME><WINDOWS><EDITIONID>CoreN</EDITIONID></WINDOWS></IMAGE>` +
	`<IMAGE INDEX="5"><NAME>Windows 11 Education</NAME><WINDOWS><EDITIONID>Education</EDITIONID></WINDOWS></IMAGE>` +
	`<IMAGE INDEX="6"><NAME>Windows 11 Pro</NAME><WINDOWS><EDITIONID>Professional</EDITIONID></WINDOWS></IMAGE>` +
	`</WIM>`

func TestReadWIMImagesFindsHomeAndPro(t *testing.T) {
	images, err := ReadWIMImages(bytes.NewReader(fakeWIM(t, win11XML, 0x02)))
	if err != nil {
		t.Fatal(err)
	}
	if len(images) != 4 || images[3].Name != "Windows 11 Pro" {
		t.Fatalf("images = %+v", images)
	}
	for edition, want := range map[string]int{EditionHome: 1, EditionPro: 6} {
		got, err := PickImage(images, edition)
		if err != nil || got != want {
			t.Errorf("PickImage(%s) = %d, %v; want %d", edition, got, err, want)
		}
	}
	// Home N is not Home: the key would not match it.
	if _, err := PickImage(images[1:], EditionHome); err == nil {
		t.Error("PickImage took CoreN for Home")
	}
}

func TestReadWIMImagesRefusesWhatItCannotRead(t *testing.T) {
	for name, b := range map[string][]byte{
		"not a wim":     append([]byte("NOTAWIM!"), make([]byte, 200)...),
		"compressed":    fakeWIM(t, win11XML, resCompressed),
		"short":         []byte("MSWIM\x00\x00\x00"),
		"no editions":   fakeWIM(t, `<WIM></WIM>`, 0),
		"broken xml":    fakeWIM(t, `<WIM><IMAGE INDEX="1">`, 0),
		"index too big": fakeWIM(t, strings.ReplaceAll(`<WIM><IMAGE INDEX="40"><WINDOWS><EDITIONID>Core</EDITIONID></WINDOWS></IMAGE></WIM>`, "\n", ""), 0),
	} {
		if _, err := ReadWIMImages(bytes.NewReader(b)); err == nil {
			t.Errorf("%s: read without an error", name)
		}
	}
}
