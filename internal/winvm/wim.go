package winvm

import (
	"bytes"
	"encoding/binary"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode/utf16"
)

// The Windows ISO's install.wim (or install.esd) lists its editions in an XML
// document the WIM header points at. Setup needs the edition's index, and
// Get-WindowsImage needs admin, so the app reads the list itself: the header,
// then the XML, which a WIM and an ESD both keep uncompressed.

// WIMImage is one edition in an install image.
type WIMImage struct {
	Index     int
	EditionID string // "Core" is Home, "Professional" is Pro
	Name      string
}

// wimMagic opens a WIM and an ESD header.
var wimMagic = []byte("MSWIM\x00\x00\x00")

// wimHeaderSize is the part of the header read here; rhXmlData ends at 96.
const wimHeaderSize = 96

// maxWIMXML caps the XML: a 32-edition image has about 100 KB.
const maxWIMXML = 4 << 20

// resCompressed is the resource flag of a compressed resource.
const resCompressed = 0x04

// ReadWIMImages reads the edition list of a WIM or ESD file.
func ReadWIMImages(r io.ReaderAt) ([]WIMImage, error) {
	h := make([]byte, wimHeaderSize)
	if _, err := r.ReadAt(h, 0); err != nil {
		return nil, fmt.Errorf("install image header: %w", err)
	}
	if !bytes.Equal(h[:8], wimMagic) {
		return nil, errors.New("not a Windows install image (no WIM header)")
	}
	// rhXmlData: 7 bytes of stored size, 1 byte of flags, the offset, the
	// original size.
	res := h[72:96]
	size := int64(binary.LittleEndian.Uint64(append(res[:7:7], 0)))
	flags := res[7]
	off := int64(binary.LittleEndian.Uint64(res[8:16]))
	if flags&resCompressed != 0 {
		return nil, errors.New("the install image's edition list is compressed")
	}
	if size < 2 || size > maxWIMXML || off < wimHeaderSize {
		return nil, fmt.Errorf("the install image's edition list has a bad size (%d bytes at %d)", size, off)
	}
	raw := make([]byte, size)
	if _, err := r.ReadAt(raw, off); err != nil {
		return nil, fmt.Errorf("install image edition list: %w", err)
	}
	return parseWIMXML(raw)
}

// parseWIMXML decodes the UTF-16LE XML document of a WIM.
func parseWIMXML(raw []byte) ([]WIMImage, error) {
	if len(raw)%2 != 0 {
		raw = raw[:len(raw)-1]
	}
	u := make([]uint16, len(raw)/2)
	for i := range u {
		u[i] = binary.LittleEndian.Uint16(raw[2*i:])
	}
	if len(u) > 0 && u[0] == 0xFEFF {
		u = u[1:]
	}
	var doc struct {
		Images []struct {
			Index   int    `xml:"INDEX,attr"`
			Name    string `xml:"NAME"`
			Edition string `xml:"WINDOWS>EDITIONID"`
		} `xml:"IMAGE"`
	}
	dec := xml.NewDecoder(strings.NewReader(string(utf16.Decode(u))))
	// The document says encoding UTF-16; it is already decoded here.
	dec.CharsetReader = func(_ string, in io.Reader) (io.Reader, error) { return in, nil }
	if err := dec.Decode(&doc); err != nil {
		return nil, fmt.Errorf("install image edition list: %w", err)
	}
	var out []WIMImage
	for _, im := range doc.Images {
		if im.Index < 1 || im.Index > 32 {
			continue
		}
		out = append(out, WIMImage{Index: im.Index, EditionID: strings.TrimSpace(im.Edition), Name: strings.TrimSpace(im.Name)})
	}
	if len(out) == 0 {
		return nil, errors.New("the install image lists no edition")
	}
	return out, nil
}

// Guest editions the Secure VM accepts (DESKTOP-VM §14, decision 9): a Home
// or a Pro key.
const (
	EditionHome = "home"
	EditionPro  = "pro"
)

// editionIDs is the EDITIONID each guest edition has in a Windows 11 image.
var editionIDs = map[string]string{EditionHome: "Core", EditionPro: "Professional"}

// PickImage is the index of edition in the image list.
func PickImage(images []WIMImage, edition string) (int, error) {
	want, ok := editionIDs[edition]
	if !ok {
		return 0, fmt.Errorf("edition %q is neither %q nor %q", edition, EditionHome, EditionPro)
	}
	for _, im := range images {
		if strings.EqualFold(im.EditionID, want) {
			return im.Index, nil
		}
	}
	return 0, fmt.Errorf("this ISO has no Windows 11 %s edition", map[string]string{EditionHome: "Home", EditionPro: "Pro"}[edition])
}
