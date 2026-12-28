// https://wiki.osdev.org/FAT

package parser

import (
	"bytes"
	"errors"
	"fmt"
	"io"
)

var (
	notFoundError = errors.New("Not found")
)

type FATContext struct {
	DiskReader        io.ReaderAt
	Profile           *FATProfile
	MBR               *MBR
	FAT32MBR          *FAT32MBR
	Bytes_per_cluster int64

	Bytes_per_sector    int64
	Sectors_per_cluster int64
	total_sectors       int64
	root_dir_sectors    int64
	data_sectors        int64
	total_clusters      int64

	number_of_fats   int64
	sectors_per_fat  int64
	reserved_sectors int64

	root_directory io.ReaderAt

	// Number of entries in the root directory
	root_entries int
}

func (self *FATContext) FATType() string {
	//https://wiki.osdev.org/FAT
	if self.MBR.Bytes_per_sector() == 0 {
		return "ExFAT"
	}

	if self.FAT32MBR != nil {
		return "FAT32"
	}

	// Only the clusters in the data area count, not the sectors used
	// by the reserved area, the FATs and the root directory.
	if self.total_clusters < 4085 {
		return "FAT12"
	}
	return "FAT16"
}

func (self *FATContext) DebugString() string {
	result := self.MBR.DebugString()

	if self.FAT32MBR != nil {
		result += "\n" + self.FAT32MBR.DebugString()
	}

	result += fmt.Sprintf("\nOffset of root directory %v\n", self.rootOffset())
	result += fmt.Sprintf("bytes_per_sector %v\n", self.Bytes_per_sector)
	result += fmt.Sprintf("total_sectors %v\n", self.total_sectors)
	result += fmt.Sprintf("bytes_per_cluster %v\n", self.Bytes_per_cluster)
	result += fmt.Sprintf("FAT Type %v\n", self.FATType())

	return result
}

func (self *FATContext) rootOffset() int64 {
	return (self.reserved_sectors +
		self.number_of_fats*self.sectors_per_fat) * self.Bytes_per_sector
}

func (self *FATContext) ListDirectory(path string) ([]*DirectoryEntry, error) {
	components := GetComponents(path)

	return self.ListDirectoryComponents(components)
}

func (self *FATContext) ListDirectoryComponents(
	components []string) ([]*DirectoryEntry, error) {

	if len(components) == 0 {
		return self.listDirectory(self.root_directory, self.root_entries), nil
	}

	stream, err := self.OpenComponents(components)
	if err != nil {
		return nil, err
	}

	if !stream.Info.IsDir {
		return nil, errors.New("Not a directory")
	}

	return self.listDirectory(stream, int(stream.file_size()/32)), nil
}

func (self *FATContext) ICat(first_cluster int32) (io.ReaderAt, error) {
	return NewFATReader(self, first_cluster)
}

func GetFATContext(reader io.ReaderAt) (*FATContext, error) {
	result := &FATContext{
		DiskReader: reader,
		Profile:    NewFATProfile(),
	}

	result.MBR = result.Profile.MBR(reader, 0)

	// Check signature - if it is invalid then try to open as FAT32
	sig := result.MBR.Signature()
	if sig != 0x28 && sig != 0x29 {
		// Maybe this is a fat32
		result.FAT32MBR = result.Profile.FAT32MBR(reader, 0)

		sig = result.FAT32MBR.Signature()
		if sig != 0x28 && sig != 0x29 {
			return nil, errors.New("Invalid signature")
		}
		result.sectors_per_fat = int64(result.FAT32MBR.SectorsPerFat())

	} else {
		result.sectors_per_fat = int64(result.MBR.Sectors_per_fat())

	}

	result.Bytes_per_sector = int64(result.MBR.Bytes_per_sector())
	if result.Bytes_per_sector == 0 {
		return nil, errors.New("invalid bytes_per_sector")
	}

	result.Sectors_per_cluster = int64(result.MBR.Sectors_per_cluster())
	result.reserved_sectors = int64(result.MBR.Reserved_sectors())
	result.number_of_fats = int64(result.MBR.Number_of_fats())
	result.Bytes_per_cluster = result.Bytes_per_sector *
		result.Sectors_per_cluster
	if result.Sectors_per_cluster == 0 {
		return nil, errors.New("invalid sectors_per_cluster")
	}

	result.total_sectors = int64(result.MBR.Small_sectors())
	if result.total_sectors == 0 {
		result.total_sectors = int64(result.MBR.Large_sectors())
	}

	// The root directory has a fixed size in FAT12 and FAT16, and
	// no space reserved for it in FAT32.
	root_directory_size := int64(result.MBR.Root_entries()) * 32
	result.root_dir_sectors = (root_directory_size +
		result.Bytes_per_sector - 1) / result.Bytes_per_sector
	result.data_sectors = result.total_sectors - result.reserved_sectors -
		result.number_of_fats*result.sectors_per_fat -
		result.root_dir_sectors
	result.total_clusters = result.data_sectors / result.Sectors_per_cluster

	// In FAT32 the root directory is a regular cluster chain.
	if result.FAT32MBR != nil {
		first_cluster := int32(result.FAT32MBR.ClusterOfRoot())
		if first_cluster < 2 {
			return nil, errors.New("invalid root cluster")
		}

		stream, err := NewFATReader(result, first_cluster)
		if err != nil {
			return nil, err
		}

		// Fail now if the root directory is not readable at all.
		_, err = stream.ReadAt(make([]byte, 32), 0)
		if err != nil {
			return nil, err
		}

		result.root_directory = stream
		result.root_entries = int(stream.file_size() / 32)
		return result, nil
	}

	root_directory := make([]byte, root_directory_size)
	_, err := reader.ReadAt(root_directory, result.rootOffset())
	if err != nil {
		return nil, err
	}
	result.root_directory = bytes.NewReader(root_directory)
	result.root_entries = int(result.MBR.Root_entries())

	return result, nil
}
