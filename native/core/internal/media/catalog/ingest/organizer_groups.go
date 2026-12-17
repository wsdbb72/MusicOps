package ingest

import (
	"maps"
	"slices"
	"strings"

	"github.com/wsdbb72/MusicOps/native/core/internal/media/metadata"
	"github.com/wsdbb72/MusicOps/native/core/internal/media/textnorm"
)

type candidateGroup struct {
	originalKind  CandidateKind
	versionGroup  string
	sharedArtwork bool
	kind          CandidateKind
	scope         string
	partition     string
	observations  []SourceObservation
}

type candidateGroups map[string]*candidateGroup

func (groups candidateGroups) add(kind CandidateKind, scope, partition string, observations ...SourceObservation) *candidateGroup {
	key := string(kind) + "\x00" + scope + "\x00" + partition
	if groups[key] == nil {
		groups[key] = &candidateGroup{originalKind: kind, kind: kind, scope: scope, partition: partition}
	}
	groups[key].observations = append(groups[key].observations, observations...)
	return groups[key]
}

type directoryObservations struct {
	kind   CandidateKind
	scope  string
	tracks []SourceObservation
}

func groupObservations(items []SourceObservation) (candidateGroups, map[string]discParentPlan) {
	filenameEvidence := prepareFilenameEvidence(items)
	locations, parentPlans := planDiscDirectories(items)
	groups := candidateGroups{}
	directories := map[string]*directoryObservations{}
	// 碟目录与其父目录的直属曲目共用一个范围。
	for i, o := range items {
		if o.ModelGroup != "" {
			o.structureDisc = o.ModelDisc
			o.InferredFields = cloneBoolMap(o.InferredFields)
			o.FieldSources = cloneStringMap(o.FieldSources)
			if o.TrackNumber != o.ModelTrack {
				o.FieldSources["track_number"] = "model_inferred"
				o.InferredFields["track_number"] = true
			}
			if o.DiscNumber != o.ModelDisc || o.FieldSources["disc_number"] == "default_fallback" {
				o.FieldSources["disc_number"] = "model_inferred"
				o.InferredFields["disc_number"] = true
			}
			o.TrackNumber, o.DiscNumber = o.ModelTrack, o.ModelDisc
			groups.add(CandidateOrdinary, "model:"+o.ModelGroup, o.ModelGroup, o)
			continue
		}
		loc := locations[i]
		kind, scope := CandidateOrdinary, loc.dir
		if loc.isDiscDir {
			kind, scope = CandidateMultiDisc, loc.parent
			o.structureDisc = parentPlans[scope].positions[loc.dir]
			if o.DiscNumber <= 0 || o.InferredFields["disc_number"] && o.FieldSources["disc_number"] != "album_title" {
				o.DiscNumber = o.structureDisc
				o.FieldSources = cloneStringMap(o.FieldSources)
				o.FieldSources["disc_number"] = "folder_structure"
			}
		} else if _, hasDiscs := parentPlans[loc.dir]; loc.dir != "" && hasDiscs {
			kind = CandidateMultiDisc
		}
		key := string(kind) + "\x00" + scope
		if directories[key] == nil {
			directories[key] = &directoryObservations{kind: kind, scope: scope}
		}
		directories[key].tracks = append(directories[key].tracks, o)
	}
	for _, key := range slices.Sorted(maps.Keys(directories)) {
		dir := directories[key]
		if dir.scope == "" && dir.kind != CandidateMultiDisc {
			groups.groupRootTracks(dir.tracks)
		} else {
			groups.groupDirectory(dir, filenameEvidence)
		}
	}
	return groups, parentPlans
}

func planDiscDirectories(items []SourceObservation) ([]observationLocation, map[string]discParentPlan) {
	locations := make([]observationLocation, len(items))
	parentDirectories := map[string]map[string]observationLocation{}
	directMax := map[string]int{}
	for i, o := range items {
		loc := locateObservation(o)
		locations[i] = loc
		if !loc.isDiscDir {
			directMax[loc.dir] = max(directMax[loc.dir], observationDiscNumber(o))
			continue
		}
		if parentDirectories[loc.parent] == nil {
			parentDirectories[loc.parent] = map[string]observationLocation{}
		}
		parentDirectories[loc.parent][loc.dir] = loc
	}
	parentPlans := map[string]discParentPlan{}
	for parent, dirs := range parentDirectories {
		parentPlans[parent] = planDiscParent(dirs, directMax[parent])
	}
	return locations, parentPlans
}

// 根目录文件没有可信的专辑目录，缺少专辑标签的曲目各自形成一个未知专辑。
func (groups candidateGroups) groupRootTracks(tracks []SourceObservation) {
	knownArtists := knownAlbumArtists(tracks, albumPartition)
	for _, o := range tracks {
		if part := compatibleAlbumPartition(albumPartition(o), knownArtists); part != "|" {
			groups.add(CandidateLooseAlbum, "", part, o)
		} else {
			groups.add(CandidateLooseUnknown, "", NormalizedPath(o.RelativePath), o)
		}
	}
}

func (groups candidateGroups) groupDirectory(dir *directoryObservations, filenameEvidence map[string]filenameNumbers) {
	group := dir.tracks
	addDirectoryGroup := func(kind CandidateKind, partition string, observations []SourceObservation) *candidateGroup {
		if dir.kind == CandidateOrdinary && directoryLooseSingles(dir.scope, observations, filenameEvidence) {
			for _, o := range observations {
				// 与根目录散曲一致，推断的目录名不进入发行标题决定。
				o.Album = ""
				groups.add(CandidateLooseUnknown, dir.scope, NormalizedPath(o.RelativePath), o)
			}
			return nil
		}
		b := groups.add(kind, dir.scope, partition, observations...)
		b.originalKind = dir.kind
		return b
	}
	albums := map[string]bool{}
	for _, o := range group {
		albums[albumEvidence(o)] = true
	}
	if len(albums) <= 1 {
		if formats := splitContinuousFormats(group, filenameEvidence); len(formats) > 0 {
			for format, tracks := range formats {
				if b := addDirectoryGroup(CandidateFormatSplit, "format:"+format, tracks); b != nil {
					b.versionGroup = "format:" + dir.scope
				}
			}
		} else {
			partitions := map[string][]SourceObservation{}
			known := knownAlbumArtists(group, albumPartition)
			majority := false
			for _, o := range group {
				key := compatibleAlbumPartition(albumPartition(o), known)
				partitions[key] = append(partitions[key], o)
				majority = majority || len(partitions[key])*2 > len(group)
			}
			if dir.kind == CandidateMultiDisc || majority || continuousObservations(group, filenameEvidence) {
				addDirectoryGroup(dir.kind, "", group)
			} else {
				for part, tracks := range partitions {
					addDirectoryGroup(CandidateSameDirSplit, part, tracks)
				}
			}
		}
		return
	}
	if continuousObservations(group, filenameEvidence) {
		addDirectoryGroup(dir.kind, "", group)
		return
	}
	formats := groupByFormat(group)
	// 相同标题组合可关联为格式版本。批次标识最终使用成员路径，避免展示名进入身份。
	versionBatches := map[string]map[*candidateGroup]bool{}
	recordBatch := func(name string, b *candidateGroup) {
		if b == nil || len(formats) < 2 {
			return
		}
		if versionBatches[name] == nil {
			versionBatches[name] = map[*candidateGroup]bool{}
		}
		versionBatches[name][b] = true
	}
	for format, tracks := range formats {
		if len(formats) > 1 && continuousEvidence(tracks, filenameEvidence, 1) != nil {
			b := addDirectoryGroup(CandidateFormatSplit, "format:"+format, tracks)
			names := map[string]bool{}
			for _, track := range tracks {
				names[albumEvidence(track)] = true
			}
			recordBatch(strings.Join(slices.Sorted(maps.Keys(names)), "\x00"), b)
			continue
		}
		missing := false
		for _, o := range tracks {
			if albumEvidence(o) == "" {
				missing = true
				break
			}
		}
		for _, o := range tracks {
			album := albumEvidence(o)
			part := album
			if missing {
				artist := o.AlbumArtist
				if metadata.FieldAuthenticity("album_artist", artist, o.FieldSources["album_artist"], o.InferredFields["album_artist"], false) != metadata.Real {
					artist = o.Artist
					if metadata.FieldAuthenticity("artist", artist, o.FieldSources["artist"], o.InferredFields["artist"], false) != metadata.Real {
						artist = ""
					}
				}
				part = textnorm.MergeKey(artist) + "|" + album
				if album == "" {
					o.Album = ""
					if part == "|" {
						part += "@" + NormalizedPath(o.RelativePath)
					}
				}
			}
			b := groups.add(CandidateSameDirSplit, dir.scope, format+"|"+part, o)
			b.originalKind = dir.kind
			batch := album
			if missing {
				batch = part
			}
			recordBatch(batch, b)
		}
	}
	linkFormatVersions(dir.scope, versionBatches)
}

func linkFormatVersions(scope string, versionBatches map[string]map[*candidateGroup]bool) {
	for _, versions := range versionBatches {
		for b := range versions {
			b.sharedArtwork = len(versionBatches) > 1
		}
		if len(versions) < 2 {
			continue
		}
		first := ""
		for b := range versions {
			for _, o := range b.observations {
				path := NormalizedPath(o.RelativePath)
				if first == "" || path < first {
					first = path
				}
			}
		}
		for b := range versions {
			b.versionGroup = "format:" + scope + ":source:" + first
		}
	}
}
