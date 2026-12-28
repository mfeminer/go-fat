package parser

import (
	"io"
	"sort"
	"strings"
	"time"
	"unicode/utf16"
)

type DirectoryEntry struct {
	Name         string
	ShortName    string
	Size         uint64
	Mtime        time.Time
	Atime        time.Time
	Ctime        time.Time
	Attribute    string
	IsDir        bool
	IsDeleted    bool
	FirstCluster int32
}

func (self *FATContext) Open(path string) (*FATReader, error) {
	stat, err := self.Stat(path)
	if err != nil {
		return nil, err
	}

	// Now try to open the stream
	stream, err := NewFATReader(self, stat.FirstCluster)
	if err != nil {
		return nil, err
	}
	stream.Info = stat

	return stream, nil
}

func (self *FATContext) OpenComponents(components []string) (*FATReader, error) {
	stat, err := self.StatComponents(components)
	if err != nil {
		return nil, err
	}

	// Now try to open the stream
	stream, err := NewFATReader(self, stat.FirstCluster)
	if err != nil {
		return nil, err
	}
	stream.Info = stat
	return stream, nil
}

func (self *FATContext) Stat(path string) (*DirectoryEntry, error) {
	components := GetComponents(path)
	return self.StatComponents(components)
}

func (self *FATContext) StatComponents(
	components []string) (*DirectoryEntry, error) {
	// Start at the root directory
	stream := self.root_directory
	directory_size := self.root_entries

component_search:
	for idx, component := range components {
		component = strings.ToLower(component)

		entries := self.listDirectory(stream, directory_size)
		if len(entries) == 0 {
			return nil, notFoundError
		}

		for _, e := range entries {
			if strings.ToLower(e.ShortName) == component ||
				strings.ToLower(e.Name) == component {

				// Report the final component
				if idx == len(components)-1 {
					return e, nil
				}

				// Recurse into directories
				if e.IsDir {
					fat_stream, err := NewFATReader(self, e.FirstCluster)
					if err != nil {
						return nil, err
					}
					// Number of entries in this directory
					directory_size = int(fat_stream.file_size() / 32)
					stream = fat_stream

					continue component_search
				}
			}
		}

		// None of the entries matches the component.
		return nil, notFoundError
	}

	// Return an entry for the root directory
	return &DirectoryEntry{
		IsDir:        true,
		FirstCluster: 0,
	}, nil
}

func (self *FATContext) listDirectory(
	stream io.ReaderAt, number_of_entries int) []*DirectoryEntry {
	results := []*DirectoryEntry{}

	// Cap the number of entries to a safe maximum. file_size() for
	// directories is derived from the cluster chain, but a corrupt
	// chain that hits the volume-size bound still produces a large
	// value; this prevents a runaway pre-allocation.
	const maxDirectoryEntries = 65536
	if number_of_entries > maxDirectoryEntries {
		number_of_entries = maxDirectoryEntries
	}

	entries := ParseArray_FolderEntry(self.Profile, stream,
		0, number_of_entries)

	type name_fragment struct {
		order int
		idx   int
		name  string
	}

	var current_name []name_fragment
	for idx, entry := range entries {
		// fmt.Println(entry.DebugString())

		// No entries are in use after the first free entry.
		short_name := entry.Name()
		if len(short_name) == 0 || short_name[0] == 0 {
			break
		}

		// The LFN flag is a combination of the other flags so it is
		// only set when all of its bits are.
		attribute := entry.Attribute()
		if attribute.Value&0x3f == 0x0f {
			lfn_entry := self.Profile.LFNEntry(stream, entry.Offset)
			current_name = append(current_name, name_fragment{
				order: int(lfn_entry.Order()),
				idx:   idx,
				name:  lfn_entry.rawName(),
			})
			continue
		}

		// The volume label is not a file.
		if attribute.IsSet("VOLUME_ID") {
			current_name = nil
			continue
		}

		sort.Slice(current_name, func(i, j int) bool {
			// If the order is the same in all parts then use the
			// index as a tie breaker.
			if current_name[i].order == current_name[j].order {
				return current_name[i].idx > current_name[j].idx
			}

			return current_name[i].order < current_name[j].order
		})

		// Decode all the fragments together because a surrogate pair
		// may be split between them.
		var utf []uint16
		for _, fragment := range current_name {
			for i := 0; i+1 < len(fragment.name); i += 2 {
				utf = append(utf, uint16(fragment.name[i])|
					uint16(fragment.name[i+1])<<8)
			}
		}
		name := strings.SplitN(string(utf16.Decode(utf)), "\x00", 2)[0]
		extension := ""

		if len(short_name) == 11 {
			extension = strings.TrimRight(short_name[8:], " \x00")
			short_name = strings.TrimRight(short_name[:8], " \x00")
			if extension != "" {
				short_name += "." + extension
			}
		}

		if len(short_name) == 0 {
			break
		}

		if name == "" {
			name = short_name
		}

		deleted := false
		if len(short_name) > 0 && short_name[0] == 0xe5 {
			deleted = true
			short_name = "_" + short_name[1:]
		}

		results = append(results, &DirectoryEntry{
			Name:      name,
			ShortName: short_name,
			Size:      uint64(entry.FileSize()),
			Ctime: time.Date(
				1980+int(entry._CreateDate()>>9),      // Year
				time.Month(entry._CreateDate()>>5&15), // Month
				int(entry._CreateDate()&31),           // Day
				int(entry._CreateTime()>>11),          // Hour
				int(entry._CreateTime()>>5&63),        // Minutes
				int(entry._CreateTime()&31)*2,         // Seconds
				int(entry._CreateTimeTenthSeconds())*10000000,
				time.UTC,
			),

			Mtime: time.Date(
				1980+int(entry._LastModDate()>>9),      // Year
				time.Month(entry._LastModDate()>>5&15), // Month
				int(entry._LastModDate()&31),           // Day
				int(entry._LastModTime()>>11),          // Hour
				int(entry._LastModTime()>>5&63),        // Minutes
				int(entry._LastModTime()&31)*2,         // Seconds
				0,
				time.UTC,
			),

			Atime: time.Date(
				1980+int(entry._LastAccessDate()>>9),      // Year
				time.Month(entry._LastAccessDate()>>5&15), // Month
				int(entry._LastAccessDate()&31),           // Day
				0,                                         // Hour
				0,                                         // Minutes
				0,                                         // Seconds
				0,
				time.UTC,
			),

			Attribute: getAttributes(entry),
			IsDir:     entry.Attribute().IsSet("DIRECTORY"),
			IsDeleted: deleted,
			FirstCluster: int32(entry._ClusterHigh())<<16 |
				int32(entry._ClusterLow()),
		})
		current_name = nil
	}

	return results
}

// The undecoded UTF16 characters in this name fragment.
func (self *LFNEntry) rawName() string {
	return ParseString(self.Reader, self.Profile.Off_LFNEntry_Name1+self.Offset, 10) +
		ParseString(self.Reader, self.Profile.Off_LFNEntry_Name2+self.Offset, 12) +
		ParseString(self.Reader, self.Profile.Off_LFNEntry_Name3+self.Offset, 4)
}

func getAttributes(entry *FolderEntry) string {
	result := ""
	attr := entry.Attribute()
	if attr.IsSet("READ_ONLY") {
		result += "R"
	}

	if attr.IsSet("HIDDEN") {
		result += "H"
	}
	if attr.IsSet("SYSTEM") {
		result += "S"
	}
	if attr.IsSet("DIRECTORY") {
		result += "D"
	}
	if attr.IsSet("ARCHIVE") {
		result += "A"
	}

	return result
}
