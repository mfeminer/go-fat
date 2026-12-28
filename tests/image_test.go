package tests

import (
	"encoding/binary"
	"fmt"
	"io"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/Velocidex/go-fat/parser"
	"github.com/alecthomas/assert"
)

const (
	sectorSize = 512

	attrReadOnly  = 0x01
	attrHidden    = 0x02
	attrSystem    = 0x04
	attrVolumeID  = 0x08
	attrDirectory = 0x10
	attrArchive   = 0x20
)

// testImage is a volume with a single FAT. Only the sectors that were
// written are kept, so large volumes do not need much memory.
type testImage struct {
	sectors             map[int64][]byte
	fat_bits            int64
	total_sectors       int64
	sectors_per_cluster int64
	root_offset         int64
	data_offset         int64
}

// newTestImage makes an empty volume. FAT32 volumes have no root_entries,
// their root directory starts at cluster 2.
func newTestImage(fat_bits, clusters,
	sectors_per_cluster, root_entries int64) *testImage {
	sectors_per_fat := ((clusters+2)*fat_bits/8)/sectorSize + 1
	root_offset := (1 + sectors_per_fat) * sectorSize
	root_dir_sectors := (root_entries*32 + sectorSize - 1) / sectorSize
	data_offset := root_offset + root_dir_sectors*sectorSize
	self := &testImage{
		sectors:             make(map[int64][]byte),
		fat_bits:            fat_bits,
		total_sectors:       data_offset/sectorSize + clusters*sectors_per_cluster,
		sectors_per_cluster: sectors_per_cluster,
		root_offset:         root_offset,
		data_offset:         data_offset,
	}

	self.write(11, uint16(sectorSize))
	self.write(13, uint8(sectors_per_cluster))
	self.write(14, uint16(1)) // Reserved sectors
	self.write(16, uint8(1))  // Number of FATs
	self.write(17, uint16(root_entries))
	self.write(32, uint32(self.total_sectors))
	if fat_bits == 32 {
		self.write(36, uint32(sectors_per_fat))
		self.write(44, uint32(2))
		self.write(66, uint8(0x29))
	} else {
		self.write(22, uint16(sectors_per_fat))
		self.write(38, uint8(0x29))
	}
	return self
}

func (self *testImage) ReadAt(buf []byte, offset int64) (int, error) {
	for i := range buf {
		sector := (offset + int64(i)) / sectorSize
		if offset < 0 || sector >= self.total_sectors {
			return i, io.EOF
		}
		buf[i] = 0
		if data, pres := self.sectors[sector]; pres {
			buf[i] = data[(offset+int64(i))%sectorSize]
		}
	}
	return len(buf), nil
}

// write stores a []byte or a little endian number.
func (self *testImage) write(offset int64, value interface{}) {
	data, _ := binary.Append(nil, binary.LittleEndian, value)
	for i, c := range data {
		sector := (offset + int64(i)) / sectorSize
		if self.sectors[sector] == nil {
			self.sectors[sector] = make([]byte, sectorSize)
		}
		self.sectors[sector][(offset+int64(i))%sectorSize] = c
	}
}

// link sets the FAT entry of each cluster to the one after it.
func (self *testImage) link(clusters ...int64) {
	for i, next := range clusters[1:] {
		cluster := clusters[i]
		switch self.fat_bits {
		case 32:
			self.write(sectorSize+cluster*4, uint32(next))
		case 16:
			self.write(sectorSize+cluster*2, uint16(next))
		case 12:
			offset := sectorSize + cluster*3/2
			value := parser.ParseUint16(self, offset)
			if cluster&1 == 1 {
				value = value&0xf | uint16(next)<<4
			} else {
				value = value&0xf000 | uint16(next)&0xfff
			}
			self.write(offset, value)
		}
	}
}

// writeChain stores the data in these clusters.
func (self *testImage) writeChain(data []byte, clusters ...int64) {
	self.link(append(clusters, 0x0fffffff)...)
	cluster_size := self.sectors_per_cluster * sectorSize
	for _, cluster := range clusters {
		size := min(cluster_size, int64(len(data)))
		self.write(self.data_offset+(cluster-2)*cluster_size, data[:size])
		data = data[size:]
	}
}

// writeRoot stores a root directory that fits in one cluster.
func (self *testImage) writeRoot(entries ...[]byte) {
	data := join(entries...)
	if self.fat_bits == 32 {
		self.writeChain(data, 2)
	} else {
		self.write(self.root_offset, data)
	}
}

func join(parts ...[]byte) []byte {
	result := []byte{}
	for _, part := range parts {
		result = append(result, part...)
	}
	return result
}

// shortEntry makes a directory entry, the name has no dot.
func shortEntry(name string, attributes byte, cluster, size int64) []byte {
	result := []byte(fmt.Sprintf("%-32s", name))
	copy(result[11:], make([]byte, 21))
	result[11] = attributes
	binary.LittleEndian.PutUint16(result[20:], uint16(cluster>>16))
	binary.LittleEndian.PutUint16(result[26:], uint16(cluster))
	binary.LittleEndian.PutUint32(result[28:], uint32(size))
	return result
}

// longEntry makes the long name entries and the entry of an empty file.
func longEntry(name, short_name string) []byte {
	units := utf16.Encode([]rune(name))
	if len(units)%13 != 0 {
		units = append(units, 0)
	}
	for len(units)%13 != 0 {
		units = append(units, 0xffff)
	}

	result := []byte{}
	for order := len(units) / 13; order > 0; order-- {
		part, _ := binary.Append(nil, binary.LittleEndian,
			units[(order-1)*13:order*13])
		entry := make([]byte, 32)
		entry[0] = byte(order)
		if len(result) == 0 {
			entry[0] |= 0x40
		}
		entry[11] = attrReadOnly | attrHidden | attrSystem | attrVolumeID
		copy(entry[1:], part[:10])
		copy(entry[14:], part[10:22])
		copy(entry[28:], part[22:])
		result = append(result, entry...)
	}
	return append(result, shortEntry(short_name, attrArchive, 0, 0)...)
}

func manyEntries(count int) (result []byte, names []string) {
	for i := 0; i < count; i++ {
		name := fmt.Sprintf("F%07d", i)
		names = append(names, name)
		result = append(result, shortEntry(name, attrArchive, 0, 0)...)
	}
	return result, names
}

func openImage(t *testing.T, image *testImage) *parser.FATContext {
	fat, err := parser.GetFATContext(image)
	assert.NoError(t, err)
	return fat
}

func listNames(t *testing.T, fat *parser.FATContext, path string) []string {
	entries, err := fat.ListDirectory(path)
	assert.NoError(t, err)

	names := []string{}
	for _, entry := range entries {
		names = append(names, entry.Name)
	}
	return names
}

func readFile(t *testing.T, fat *parser.FATContext, path string) string {
	stream, err := fat.Open(path)
	assert.NoError(t, err)

	data, err := io.ReadAll(io.NewSectionReader(stream, 0, 1<<32))
	assert.NoError(t, err)
	return string(data)
}

func countRuns(t *testing.T, fat *parser.FATContext, cluster int64) int {
	stream, err := parser.NewFATReader(fat, int32(cluster))
	assert.NoError(t, err)
	return len(stream.Runs())
}

func TestFAT32RootDirectory(t *testing.T) {
	// More than 16kb in a fragmented chain that does not start at
	// cluster 2.
	image := newTestImage(32, 1000, 1, 0)
	image.write(44, uint32(5))
	root, names := manyEntries(700)
	root = append(root, shortEntry("LAST", attrArchive, 200, 4)...)
	chain := []int64{}
	for i := int64(0); i < 44; i++ {
		chain = append(chain, 5+i*3)
	}
	image.writeChain(root, chain...)
	image.writeChain([]byte("last"), 200)

	fat := openImage(t, image)
	assert.Equal(t, append(names, "LAST"), listNames(t, fat, "/"))
	assert.Equal(t, "last", readFile(t, fat, "/LAST"))
}

func TestFixedRootDirectory(t *testing.T) {
	for _, test := range []struct{ fat_bits, clusters, root_entries int64 }{
		{12, 2000, 224},
		{12, 2000, 100}, // Not a whole number of sectors.
		{16, 5000, 512},
		{16, 5000, 4096}, // The size does not fit in 16 bits.
	} {
		image := newTestImage(test.fat_bits, test.clusters, 1, test.root_entries)
		root, names := manyEntries(int(test.root_entries) - 1)
		image.writeRoot(root, shortEntry("LAST", attrArchive, 2, 4))
		// This is right behind the root directory.
		image.writeChain([]byte("last"), 2)

		fat := openImage(t, image)
		assert.Equal(t, append(names, "LAST"), listNames(t, fat, "/"))
		assert.Equal(t, "last", readFile(t, fat, "/LAST"))
	}
}

func TestFileAttributes(t *testing.T) {
	image := newTestImage(32, 100, 1, 0)
	image.writeRoot(
		shortEntry("READONLY", attrReadOnly, 0, 0),
		shortEntry("HIDDEN", attrHidden|attrArchive, 0, 0),
		shortEntry("SYSTEM", attrSystem, 0, 0),
		shortEntry("ALL", attrReadOnly|attrHidden|attrSystem|attrArchive, 0, 0),
		shortEntry("HIDDIR", attrHidden|attrSystem|attrDirectory, 5, 0),
		shortEntry("PLAIN", attrArchive, 0, 0))
	image.writeChain(shortEntry("INNER", attrHidden, 0, 0), 5)

	fat := openImage(t, image)
	assert.Equal(t, []string{"READONLY", "HIDDEN", "SYSTEM", "ALL",
		"HIDDIR", "PLAIN"}, listNames(t, fat, "/"))
	assert.Equal(t, []string{"INNER"}, listNames(t, fat, "/HIDDIR"))

	stat, err := fat.Stat("/ALL")
	assert.NoError(t, err)
	assert.Equal(t, "RHSA", stat.Attribute)
}

func TestVolumeLabel(t *testing.T) {
	image := newTestImage(32, 100, 1, 0)
	image.writeRoot(
		shortEntry("MY LABEL", attrVolumeID, 0, 0),
		shortEntry("PLAIN", attrArchive, 0, 0),
		shortEntry("MY LABEL", attrVolumeID|attrArchive, 0, 0),
		longEntry("thirteen char", "THIRTE~1"),
		// This is not a part of a long name.
		shortEntry("MY LABEL", attrReadOnly|attrHidden|attrSystem|
			attrVolumeID|attrArchive, 0, 0),
		shortEntry("PLAIN2", attrArchive, 0, 0),
		// The long name belongs to the label.
		longEntry("orphan", "LABEL")[:32],
		shortEntry("MY LABEL", attrVolumeID, 0, 0),
		shortEntry("PLAIN3", attrArchive, 0, 0))
	assert.Equal(t, []string{"PLAIN", "thirteen char", "PLAIN2", "PLAIN3"},
		listNames(t, openImage(t, image), "/"))
}

func TestFirstFreeEntryEndsDirectory(t *testing.T) {
	for _, stale := range [][]byte{
		shortEntry("STALE", attrArchive, 0, 0),
		longEntry("stale long name", "STALE"),
	} {
		stale[0] = 0
		image := newTestImage(32, 100, 1, 0)
		image.writeRoot(shortEntry("FIRST", attrArchive, 0, 0), stale,
			shortEntry("STALE2", attrArchive, 0, 0))
		assert.Equal(t, []string{"FIRST"},
			listNames(t, openImage(t, image), "/"))
	}
}

func TestLoopingChain(t *testing.T) {
	for _, test := range []struct{ fat_bits, clusters, root_entries int64 }{
		{12, 100, 16}, {16, 5000, 16}, {32, 100, 0},
	} {
		// Every length, and every cluster the last one can go back to.
		for length := int64(1); length <= 12; length++ {
			for back := int64(0); back < length; back++ {
				image := newTestImage(
					test.fat_bits, test.clusters, 1, test.root_entries)
				entries, names := manyEntries(int(length) * sectorSize / 32)
				chain := []int64{}
				for i := int64(0); i < length; i++ {
					chain = append(chain, 50-i*2)
				}
				image.writeRoot(shortEntry("DIR", attrDirectory, chain[0], 0))
				image.writeChain(entries, chain...)
				image.link(chain[length-1], chain[back])

				fat := openImage(t, image)
				assert.Equal(t, int(length), countRuns(t, fat, chain[0]))
				assert.Equal(t, names, listNames(t, fat, "/DIR"))
			}
		}
	}
}

func TestLongLoopingChain(t *testing.T) {
	// The loop is almost as long as the volume.
	for _, test := range []struct{ fat_bits, clusters, root_entries int64 }{
		{12, 4000, 16}, {16, 5000, 16}, {32, 5000, 0},
	} {
		for _, back := range []int64{0, 1, 100, test.clusters / 2} {
			image := newTestImage(
				test.fat_bits, test.clusters, 1, test.root_entries)
			image.link(2, 0x0fffffff)
			chain := []int64{}
			for i := int64(3); i < test.clusters+2; i++ {
				chain = append(chain, i)
			}
			image.link(append(chain, chain[back])...)
			assert.Equal(t, len(chain),
				countRuns(t, openImage(t, image), chain[0]))
		}
	}
}

func TestLargeDirectory(t *testing.T) {
	// The number of entries in a directory is limited to 65536.
	image := newTestImage(32, 5000, 1, 0)
	root, names := manyEntries(65536 + 100)
	chain := []int64{}
	for i := 0; i < len(root); i += sectorSize {
		chain = append(chain, int64(i/sectorSize)+2)
	}
	image.writeChain(root, chain...)
	assert.Equal(t, len(names)-100,
		len(listNames(t, openImage(t, image), "/")))
}

func TestLoopingFAT32RootDirectory(t *testing.T) {
	image := newTestImage(32, 100, 1, 0)
	root, names := manyEntries(2 * sectorSize / 32)
	image.writeChain(root, 2, 7)
	image.link(7, 2)

	fat := openImage(t, image)
	assert.Equal(t, names, listNames(t, fat, "/"))
	_, err := fat.Stat("/NONE")
	assert.Error(t, err)
}

func TestFATType(t *testing.T) {
	for _, test := range []struct {
		fat_bits, clusters, sectors_per_cluster, root_entries int64
	}{
		{12, 4084, 4, 512},
		{16, 4085, 4, 512},
		{16, 65300, 4, 512},
		{16, 65524, 4, 512},
		// FAT32 has its own boot sector, also when it has few clusters.
		{32, 100, 1, 0},
		{32, 5000, 1, 0},
	} {
		image := newTestImage(test.fat_bits, test.clusters,
			test.sectors_per_cluster, test.root_entries)
		cluster_size := int(test.sectors_per_cluster) * sectorSize
		content := strings.Repeat("a", cluster_size) +
			strings.Repeat("b", cluster_size) + "tail"
		image.writeRoot(shortEntry("FILE", attrArchive, 10, int64(len(content))))
		image.writeChain([]byte(content), 10, 31, 20)

		fat := openImage(t, image)
		assert.Equal(t, fmt.Sprintf("FAT%d", test.fat_bits), fat.FATType())
		assert.True(t, content == readFile(t, fat, "/FILE"),
			"%d clusters", test.clusters)
	}
}

func TestSurrogatePairInLongName(t *testing.T) {
	// The name is stored in parts of 5, 6 and 2 characters.
	for _, prefix := range []int{3, 4, 10, 12, 25} {
		name := strings.Repeat("a", prefix) + "\U0001F600.txt"
		image := newTestImage(32, 100, 1, 0)
		image.writeRoot(longEntry(name, "SHORT"))

		fat := openImage(t, image)
		assert.Equal(t, []string{name}, listNames(t, fat, "/"))
		stat, err := fat.Stat("/" + name)
		assert.NoError(t, err)
		assert.Equal(t, "SHORT", stat.ShortName)
	}
}

func TestByteOrderMarkInLongName(t *testing.T) {
	name := "\uFEFFa name that starts with a mark.txt"
	image := newTestImage(32, 100, 1, 0)
	image.writeRoot(longEntry(name, "SHORT"))
	assert.Equal(t, []string{name}, listNames(t, openImage(t, image), "/"))
}

func TestChainWithCluster2(t *testing.T) {
	for _, test := range []struct{ fat_bits, clusters, root_entries int64 }{
		{12, 100, 16}, {16, 5000, 16}, {32, 100, 0},
	} {
		image := newTestImage(
			test.fat_bits, test.clusters, 1, test.root_entries)
		image.write(44, uint32(4)) // Only used for FAT32
		image.link(4, 0x0fffffff)
		image.link(7, 2, 9, 0x0fffffff)
		assert.Equal(t, 3, countRuns(t, openImage(t, image), 7))
	}
}

func TestFAT32BadClusterMark(t *testing.T) {
	// A large volume can have a cluster 0x0FFFFF7, the mark for bad
	// clusters is 0x0FFFFFF7.
	const cluster = 0x0FFFFF7
	image := newTestImage(32, cluster+100, 1, 0)
	image.link(2, 0x0fffffff)
	image.link(5, cluster, 6, 0x0FFFFFF7)
	assert.Equal(t, 3, countRuns(t, openImage(t, image), 5))
}

func TestInvalidRootCluster(t *testing.T) {
	// 0 and 1 are not clusters, the last one is outside the volume.
	for _, cluster := range []uint32{0, 1, 5000} {
		image := newTestImage(32, 100, 1, 0)
		image.write(44, cluster)
		_, err := parser.GetFATContext(image)
		assert.Error(t, err)
	}
}

func TestInvalidSectorsPerCluster(t *testing.T) {
	image := newTestImage(16, 5000, 1, 16)
	image.write(13, uint8(0))
	_, err := parser.GetFATContext(image)
	assert.Error(t, err)
}
