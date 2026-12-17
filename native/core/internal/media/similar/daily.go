package similar

// 每日推荐混合生成：按用户/日期/批次固定随机种子，从已索引曲目中
// 搭配熟悉曲目与新鲜曲目，并限制同艺人/同专辑连续重复。

import (
	"cmp"
	"crypto/sha256"
	"math"
	"math/rand/v2"
	"slices"
	"strconv"
)

const (
	FamiliarTarget = 30
	FreshTarget    = 20
	MixSize        = FamiliarTarget + FreshTarget
)

// DailyTrack 是调用方提供的单曲收听状态；未出现在索引中的状态会被忽略。
type DailyTrack struct {
	ID            string   `json:"id"`
	Weight        float64  `json:"weight"`
	Plays         int      `json:"plays"`
	DaysSincePlay *float64 `json:"days_since_play"`
	Blocked       bool     `json:"blocked"`
	LastMix       string   `json:"last_mix"`
}

type dailyCandidate struct {
	TrackIdentity
	sound                 SoundTrack
	indexed               bool
	weight, daysSincePlay float64
	plays                 int
	blocked               bool
	lastMix               string
	center                int
	similarity            float64
	artistKey, albumKey   string
}

type dailySelection struct {
	familiar, fresh []*dailyCandidate
	artists         map[string]int
	albums          map[string]int
	titles          map[[2]string]bool
}

func (s *dailySelection) allowed(t *dailyCandidate) bool {
	return s.artists[t.artistKey] < 2 && s.albums[t.albumKey] < 2 && !s.titles[[2]string{t.artistKey, TitleKey(t.Title)}]
}

func (s *dailySelection) take(t *dailyCandidate, fresh bool) {
	s.artists[t.artistKey]++
	s.albums[t.albumKey]++
	s.titles[[2]string{t.artistKey, TitleKey(t.Title)}] = true
	if fresh {
		s.fresh = append(s.fresh, t)
	} else {
		s.familiar = append(s.familiar, t)
	}
}

func (s *dailySelection) remaining() int { return MixSize - len(s.familiar) - len(s.fresh) }

type dailyWeighted struct {
	t     *dailyCandidate
	score float64
}

// 每首候选用指数分布的到达时间排序，等价于按权重逐次无放回抽样。
func drawDaily(pool []dailyWeighted, n int, fresh bool, s *dailySelection, rng *rand.Rand) {
	if n <= 0 {
		return
	}
	for i := range pool {
		pool[i].score = rng.ExpFloat64() / max(pool[i].score, 1e-9)
	}
	slices.SortStableFunc(pool, func(a, b dailyWeighted) int { return cmp.Compare(a.score, b.score) })
	for _, item := range pool {
		if n <= 0 || s.remaining() == 0 {
			break
		}
		if s.allowed(item.t) {
			s.take(item.t, fresh)
			n--
		}
	}
}

type dailyCenter struct {
	vector *Center
	weight float64
}

func nearestDaily(sound SoundTrack, centers []dailyCenter) (int, float64) {
	best, score := 0, math.Inf(-1)
	for i, c := range centers {
		if v := sound.Cosine(c.vector); v > score {
			best, score = i, v
		}
	}
	return best, score
}

func unitDaily(v *Center) {
	var sum float64
	for _, x := range v {
		sum += x * x
	}
	if sum > 0 {
		norm := math.Sqrt(sum)
		for i := range v {
			v[i] /= norm
		}
	}
}

// clusterDaily 用权重最高的歌初始化，再以距已有中心最远的种子初始化其他中心。
func clusterDaily(taste []*dailyCandidate) []dailyCenter {
	if len(taste) == 0 {
		return nil
	}
	slices.SortStableFunc(taste, func(a, b *dailyCandidate) int { return cmp.Compare(b.weight, a.weight) })
	taste = taste[:min(len(taste), 200)]
	k := min(4, max(1, int(math.Round(math.Sqrt(float64(len(taste))/10)))))
	var centers []dailyCenter
	seed := taste[0]
	for range k {
		v := new(Center)
		seed.sound.AddTo(v, 1)
		centers = append(centers, dailyCenter{vector: v})
		least := 1.0
		seed = nil
		for _, t := range taste {
			_, score := nearestDaily(t.sound, centers)
			if score < least-1e-10 {
				least, seed = score, t
			}
		}
		if seed == nil {
			break
		}
	}
	assignments := make([]int, len(taste))
	for iter := 0; iter < 30; iter++ {
		next := make([]dailyCenter, len(centers))
		for i := range next {
			next[i].vector = new(Center)
		}
		changed := false
		for i, t := range taste {
			at, _ := nearestDaily(t.sound, centers)
			if assignments[i] != at {
				changed = true
				assignments[i] = at
			}
			next[at].weight += t.weight
			t.sound.AddTo(next[at].vector, t.weight)
		}
		for i := range next {
			if next[i].weight > 0 {
				unitDaily(next[i].vector)
			} else {
				next[i].vector = centers[i].vector
			}
		}
		centers = next
		if iter > 0 && !changed {
			break
		}
	}
	return slices.DeleteFunc(centers, func(c dailyCenter) bool { return c.weight == 0 })
}

// DailyMix 生成当天的熟悉/新鲜混合推荐；返回的 freshIDs 为新鲜部分，
// ids 为交错后的完整顺序。曲目不足 10 首时返回 nil, nil, false。
func (idx *RecommendationIndex) DailyMix(states []DailyTrack, user, date string, generation int) ([]string, []string, bool) {
	if idx == nil || idx.index == nil {
		return nil, nil, false
	}
	byID := make(map[string]*dailyCandidate, idx.index.Len())
	idx.EachTrack(func(identity TrackIdentity, sound SoundTrack) {
		if identity.ID == "" {
			return
		}
		artist := identity.Artist
		if artist == "" {
			artist = "id:" + identity.ID
		}
		album := identity.Album
		if album == "" {
			album = "id:" + identity.ID
		}
		byID[identity.ID] = &dailyCandidate{
			TrackIdentity: identity, sound: sound, indexed: true,
			daysSincePlay: 90, artistKey: artist, albumKey: album,
		}
	})
	for _, state := range states {
		t := byID[state.ID]
		if t == nil {
			continue
		}
		t.weight = state.Weight
		t.plays = state.Plays
		t.blocked = state.Blocked
		t.lastMix = state.LastMix
		if state.DaysSincePlay != nil {
			t.daysSincePlay = *state.DaysSincePlay
		}
	}
	tracks := make([]*dailyCandidate, 0, len(byID))
	for _, t := range byID {
		tracks = append(tracks, t)
	}
	return generateDaily(tracks, user, date, generation)
}

func generateDaily(tracks []*dailyCandidate, user, date string, generation int) ([]string, []string, bool) {
	seed := sha256.Sum256([]byte(user + "/" + date + "/" + strconv.Itoa(generation)))
	rng := rand.New(rand.NewChaCha8(seed))
	// 固定同权重及同相似度的次序，使随机序列不依赖 map 的迭代顺序。
	slices.SortFunc(tracks, func(a, b *dailyCandidate) int { return cmp.Compare(a.ID, b.ID) })
	taste := make([]*dailyCandidate, 0)
	var hasTaste bool
	for _, t := range tracks {
		if t.blocked || t.weight <= 0 {
			continue
		}
		hasTaste = true
		if t.indexed {
			taste = append(taste, t)
		}
	}
	centers := clusterDaily(taste)
	if len(centers) > 0 {
		for _, t := range tracks {
			if t.indexed && !t.blocked && t.plays <= 2 {
				t.center, t.similarity = nearestDaily(t.sound, centers)
			}
		}
	}
	s := dailySelection{artists: map[string]int{}, albums: map[string]int{}, titles: map[[2]string]bool{}}
	groups := map[string][]*dailyCandidate{}
	for _, t := range tracks {
		if !t.blocked && t.lastMix != date {
			groups[t.lastMix] = append(groups[t.lastMix], t)
		}
	}
	dates := make([]string, 0, len(groups))
	for d := range groups {
		dates = append(dates, d)
	}
	slices.Sort(dates)
	// 空日期（未推荐）优先；历史推荐按日期由早到晚补。最后才允许熟悉部分使用近期播放。
	for _, allowRecent := range []bool{false, true} {
		for _, d := range dates {
			if s.remaining() == 0 {
				break
			}
			if !hasTaste {
				drawGenresDaily(groups[d], &s, rng)
				continue
			}
			selectDailyGroup(groups[d], centers, allowRecent, &s, rng)
		}
	}
	if s.remaining() > MixSize-10 {
		return nil, nil, false
	}
	ids, fresh := interleaveDaily(s.familiar, s.fresh)
	return ids, fresh, true
}

func selectDailyGroup(group []*dailyCandidate, centers []dailyCenter, allowRecent bool, s *dailySelection, rng *rand.Rand) {
	familiar := func(n int) {
		pool := make([]dailyWeighted, 0)
		for _, t := range group {
			if t.weight > 0 && (allowRecent || t.daysSincePlay >= 14) && s.allowed(t) {
				pool = append(pool, dailyWeighted{t, t.weight * (0.5 + min(t.daysSincePlay, 90)/90)})
			}
		}
		drawDaily(pool, n, false, s, rng)
	}
	familiar(max(0, FamiliarTarget-len(s.familiar)))
	fresh := make([][]dailyWeighted, len(centers))
	for _, t := range group {
		if len(centers) > 0 && t.indexed && t.plays <= 2 && s.allowed(t) {
			fresh[t.center] = append(fresh[t.center], dailyWeighted{t, t.similarity})
		}
	}
	fillFreshDaily(fresh, centers, max(0, FreshTarget-len(s.fresh)), s, rng)
	if s.remaining() > 0 {
		familiar(s.remaining())
		fillFreshDaily(fresh, centers, s.remaining(), s, rng)
	}
}

func fillFreshDaily(groups [][]dailyWeighted, centers []dailyCenter, n int, s *dailySelection, rng *rand.Rand) {
	if n <= 0 || len(centers) == 0 {
		return
	}
	quotas := make([]int, len(centers))
	// 逐个分配席位，并把容量不足的中心的名额分给其余中心。
	for range n {
		winner := -1
		best := -1.0
		for i, c := range centers {
			if len(groups[i]) <= quotas[i] {
				continue
			}
			priority := c.weight / float64(quotas[i]+1)
			if priority > best {
				winner, best = i, priority
			}
		}
		if winner < 0 {
			break
		}
		quotas[winner]++
	}
	var reserves []dailyWeighted
	for i, pool := range groups {
		slices.SortStableFunc(pool, func(a, b dailyWeighted) int { return cmp.Compare(b.score, a.score) })
		eligible := make([]dailyWeighted, 0, len(pool))
		for _, w := range pool {
			if s.allowed(w.t) {
				eligible = append(eligible, w)
			}
		}
		size := min(len(eligible), 3*quotas[i])
		// 负余弦时平移抽样权重，仍优先接近中心的歌。
		if size > 0 {
			top := slices.Clone(eligible[:size])
			offset := min(0, top[size-1].score)
			for j := range top {
				top[j].score -= offset
			}
			before := len(s.fresh)
			drawDaily(top, quotas[i], true, s, rng)
			n -= len(s.fresh) - before
		}
		reserves = append(reserves, eligible...)
	}
	if n > 0 && s.remaining() > 0 {
		slices.SortStableFunc(reserves, func(a, b dailyWeighted) int { return cmp.Compare(b.score, a.score) })
		for len(reserves) > 0 && n > 0 && s.remaining() > 0 {
			pool := make([]dailyWeighted, 0, 3*n)
			for len(reserves) > 0 && len(pool) < 3*n {
				w := reserves[0]
				reserves = reserves[1:]
				if s.allowed(w.t) {
					pool = append(pool, w)
				}
			}
			if len(pool) == 0 {
				break
			}
			offset := min(0, pool[len(pool)-1].score)
			for i := range pool {
				pool[i].score -= offset
			}
			before := len(s.fresh)
			drawDaily(pool, n, true, s, rng)
			n -= len(s.fresh) - before
		}
	}
}

func drawGenresDaily(tracks []*dailyCandidate, s *dailySelection, rng *rand.Rand) {
	buckets := map[string][]*dailyCandidate{}
	for _, t := range tracks {
		if !t.indexed || t.plays > 2 || !s.allowed(t) {
			continue
		}
		if genre := t.sound.MainGenre(); genre != "" {
			buckets[genre] = append(buckets[genre], t)
		}
	}
	keys := make([]string, 0, len(buckets))
	for k := range buckets {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	rng.Shuffle(len(keys), func(i, j int) { keys[i], keys[j] = keys[j], keys[i] })
	for _, k := range keys {
		b := buckets[k]
		rng.Shuffle(len(b), func(i, j int) { b[i], b[j] = b[j], b[i] })
	}
	for len(keys) > 0 && s.remaining() > 0 {
		active := keys[:0]
		for _, k := range keys {
			b := buckets[k]
			for len(b) > 0 && !s.allowed(b[0]) {
				b = b[1:]
			}
			if len(b) > 0 && s.remaining() > 0 {
				s.take(b[0], true)
				buckets[k] = b[1:]
				if len(b) > 1 {
					active = append(active, k)
				}
			}
		}
		keys = active
	}
}

func interleaveDaily(familiar, fresh []*dailyCandidate) ([]string, []string) {
	freshIDs := make([]string, 0, len(fresh))
	for _, t := range fresh {
		freshIDs = append(freshIDs, t.ID)
	}
	pools := [2][]*dailyCandidate{familiar, fresh}
	var ordered []*dailyCandidate
	prev := ""
	for len(pools[0])+len(pools[1]) > 0 {
		prefer := 0
		// 按已选择的比例取下一首，避免把多出的熟悉曲目全部堆在末尾。
		if len(pools[1])*len(familiar) > len(pools[0])*len(fresh) {
			prefer = 1
		}
		var pick *dailyCandidate
		for _, part := range []int{prefer, 1 - prefer} {
			pool := pools[part]
			i := slices.IndexFunc(pool, func(t *dailyCandidate) bool { return t.artistKey != prev })
			if i >= 0 {
				pick = pool[i]
				pools[part] = slices.Delete(pool, i, i+1)
				break
			}
		}
		if pick == nil {
			// 只剩与末首相同的艺人时，插到此前两侧艺人都不同的位置。
			part := 0
			if len(pools[0]) == 0 {
				part = 1
			}
			pick = pools[part][0]
			pools[part] = pools[part][1:]
			i := 0
			for i < len(ordered) && (ordered[i].artistKey == pick.artistKey || (i > 0 && ordered[i-1].artistKey == pick.artistKey)) {
				i++
			}
			ordered = slices.Insert(ordered, i, pick)
		} else {
			ordered = append(ordered, pick)
		}
		prev = ordered[len(ordered)-1].artistKey
	}
	ids := make([]string, len(ordered))
	for i, t := range ordered {
		ids[i] = t.ID
	}
	return ids, freshIDs
}
