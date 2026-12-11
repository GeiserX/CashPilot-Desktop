package statebackup

import (
	"encoding/binary"
	"errors"
	"strings"
	"testing"
)

// A file that is not a backup says what it is not, under the product's name.
func TestAFileThatIsNotABackupIsRefusedByName(t *testing.T) {
	tooLong := make([]byte, 4)
	binary.BigEndian.PutUint32(tooLong, 99)
	notJSON := append(binary.BigEndian.AppendUint32(nil, 3), "abc"...)
	for name, file := range map[string][]byte{
		"shorter than the header length": []byte("ab"),
		"header longer than the file":    tooLong,
		"header that is not a backup's":  notJSON,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := ReadHeader(file)
			if !errors.Is(err, ErrBackup) || !strings.Contains(err.Error(), "not a CashPilotClub backup file") {
				t.Fatalf("ReadHeader = %v, want the refusal that names CashPilotClub", err)
			}
		})
	}
}
