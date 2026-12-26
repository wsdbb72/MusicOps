// Package artistnorm normalizes artist credits for grouping and matching.
// It only folds display variants that identify the same act; it does not
// translate arbitrary names or guess relationships between artists.
package artistnorm

import (
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"

	mediatextnorm "github.com/wsdbb72/MusicOps/native/core/internal/media/textnorm"
)

type aliasGroup struct {
	canonical string
	aliases   []string
}

var aliasGroups = []aliasGroup{
	{canonical: "周杰伦", aliases: []string{"周杰伦", "周傑倫", "Jay Chou", "JayChou", "Zhou Jielun", "ZhouJielun"}},
	{canonical: "陈奕迅", aliases: []string{"陈奕迅", "陳奕迅", "Eason Chan", "EasonChan"}},
	{canonical: "林俊杰", aliases: []string{"林俊杰", "林俊傑", "JJ Lin", "JJLin"}},
	{canonical: "蔡依林", aliases: []string{"蔡依林", "Jolin Tsai", "JolinTsai"}},
	{canonical: "王力宏", aliases: []string{"王力宏", "Leehom Wang", "Wang Leehom", "LeehomWang", "WangLeehom"}},
	{canonical: "孙燕姿", aliases: []string{"孙燕姿", "孫燕姿", "Stefanie Sun", "StefanieSun"}},
	{canonical: "张学友", aliases: []string{"张学友", "張學友", "Jacky Cheung", "JackyCheung"}},
	{canonical: "刘德华", aliases: []string{"刘德华", "劉德華", "Andy Lau", "AndyLau"}},
	{canonical: "张惠妹", aliases: []string{"张惠妹", "張惠妹", "A-Mei", "AMei", "A Mei", "aMEI"}},
	{canonical: "邓紫棋", aliases: []string{"邓紫棋", "鄧紫棋", "G.E.M.", "G.E.M", "Gloria Tang", "GloriaTang"}},
	{canonical: "五月天", aliases: []string{"五月天", "Mayday"}},
	{canonical: "陶喆", aliases: []string{"陶喆", "陶吉吉", "David Tao", "DavidTao"}},
	{canonical: "王菲", aliases: []string{"王菲", "Faye Wong", "FayeWong"}},
	{canonical: "张国荣", aliases: []string{"张国荣", "張國榮", "Leslie Cheung", "LeslieCheung"}},
	{canonical: "梅艳芳", aliases: []string{"梅艳芳", "梅艷芳", "Anita Mui", "AnitaMui"}},
	{canonical: "谭咏麟", aliases: []string{"谭咏麟", "譚詠麟", "Alan Tam", "AlanTam"}},
	{canonical: "陈百强", aliases: []string{"陈百强", "陳百強", "Danny Chan", "DannyChan"}},
	{canonical: "黎明", aliases: []string{"黎明", "Leon Lai", "LeonLai"}},
	{canonical: "郭富城", aliases: []string{"郭富城", "Aaron Kwok", "AaronKwok"}},
	{canonical: "林忆莲", aliases: []string{"林忆莲", "林憶蓮", "Sandy Lam", "SandyLam"}},
	{canonical: "莫文蔚", aliases: []string{"莫文蔚", "Karen Mok", "KarenMok"}},
	{canonical: "梁静茹", aliases: []string{"梁静茹", "梁靜茹", "Fish Leong", "FishLeong"}},
	{canonical: "张韶涵", aliases: []string{"张韶涵", "張韶涵", "Angela Chang", "AngelaChang"}},
	{canonical: "田馥甄", aliases: []string{"田馥甄", "Hebe Tien", "HebeTien"}},
	{canonical: "林宥嘉", aliases: []string{"林宥嘉", "Yoga Lin", "YogaLin"}},
	{canonical: "李荣浩", aliases: []string{"李荣浩", "李榮浩", "Ronghao Li", "Li Ronghao"}},
	{canonical: "薛之谦", aliases: []string{"薛之谦", "薛之謙", "Joker Xue", "JokerXue"}},
	{canonical: "毛不易", aliases: []string{"毛不易", "Mao Buyi", "MaoBuyi"}},
	{canonical: "周深", aliases: []string{"周深", "Zhou Shen", "ZhouShen", "Charlie Zhou"}},
	{canonical: "华晨宇", aliases: []string{"华晨宇", "華晨宇", "Hua Chenyu", "HuaChenyu"}},
	{canonical: "许嵩", aliases: []string{"许嵩", "許嵩", "Vae Xu", "Vae"}},
	{canonical: "汪苏泷", aliases: []string{"汪苏泷", "汪蘇瀧", "Silence Wang", "SilenceWang"}},
	{canonical: "方大同", aliases: []string{"方大同", "Khalil Fong", "KhalilFong"}},
	{canonical: "张敬轩", aliases: []string{"张敬轩", "張敬軒", "Hins Cheung", "HinsCheung"}},
	{canonical: "杨千嬅", aliases: []string{"杨千嬅", "楊千嬅", "Miriam Yeung", "MiriamYeung"}},
	{canonical: "容祖儿", aliases: []string{"容祖儿", "容祖兒", "Joey Yung", "JoeyYung"}},
	{canonical: "古巨基", aliases: []string{"古巨基", "Leo Ku", "LeoKu"}},
	{canonical: "李克勤", aliases: []string{"李克勤", "Hacken Lee", "HackenLee"}},
	{canonical: "陈慧琳", aliases: []string{"陈慧琳", "陳慧琳", "Kelly Chen", "KellyChen"}},
	{canonical: "郑秀文", aliases: []string{"郑秀文", "鄭秀文", "Sammi Cheng", "SammiCheng"}},
	{canonical: "谢霆锋", aliases: []string{"谢霆锋", "謝霆鋒", "Nicholas Tse", "NicholasTse"}},
	{canonical: "任贤齐", aliases: []string{"任贤齐", "任賢齊", "Richie Jen", "RichieJen"}},
	{canonical: "伍佰", aliases: []string{"伍佰", "Wu Bai", "WuBai"}},
	{canonical: "罗大佑", aliases: []string{"罗大佑", "羅大佑", "Lo Ta-Yu", "Lo Ta Yu"}},
	{canonical: "李宗盛", aliases: []string{"李宗盛", "Jonathan Lee", "JonathanLee"}},
	{canonical: "齐秦", aliases: []string{"齐秦", "齊秦", "Chyi Chin", "ChyiChin"}},
	{canonical: "蔡琴", aliases: []string{"蔡琴", "Tsai Chin", "TsaiChin"}},
	{canonical: "费玉清", aliases: []string{"费玉清", "費玉清", "Fei Yu-Ching", "Fei Yu Ching"}},
	{canonical: "邓丽君", aliases: []string{"邓丽君", "鄧麗君", "Teresa Teng", "TeresaTeng"}},
	{canonical: "宇多田光", aliases: []string{"宇多田光", "宇多田ヒカル", "Utada Hikaru", "Hikaru Utada"}},
	{canonical: "米津玄师", aliases: []string{"米津玄师", "米津玄師", "Kenshi Yonezu", "KenshiYonezu"}},
	{canonical: "久石让", aliases: []string{"久石让", "久石譲", "Joe Hisaishi", "JoeHisaishi"}},
	{canonical: "坂本龙一", aliases: []string{"坂本龙一", "坂本龍一", "Ryuichi Sakamoto", "RyuichiSakamoto"}},
	{canonical: "中岛美雪", aliases: []string{"中岛美雪", "中島みゆき", "Miyuki Nakajima", "MiyukiNakajima"}},
	{canonical: "滨崎步", aliases: []string{"滨崎步", "浜崎あゆみ", "Ayumi Hamasaki", "AyumiHamasaki"}},
	{canonical: "仓木麻衣", aliases: []string{"仓木麻衣", "倉木麻衣", "Mai Kuraki", "MaiKuraki"}},
}

var latinAliasByCanonical = func() map[string]string {
	out := make(map[string]string, len(aliasGroups))
	for _, group := range aliasGroups {
		for _, alias := range group.aliases {
			trimmed := strings.TrimSpace(alias)
			if trimmed == "" || !isLatinDisplayName(trimmed) {
				continue
			}
			out[strings.TrimSpace(group.canonical)] = trimmed
			break
		}
	}
	return out
}()

func isLatinDisplayName(value string) bool {
	hasLatin := false
	for _, r := range value {
		if unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r) {
			return false
		}
		if (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') {
			hasLatin = true
		}
	}
	return hasLatin
}

// LatinAlias returns the primary Latin/English alias for a known artist when
// available (for example "周杰伦" -> "Jay Chou"), useful as a secondary search
// query on Western-indexed catalogues such as Qobuz and Apple Music.
func LatinAlias(value string) string {
	canonical := Canonical(value)
	if canonical == "" {
		return ""
	}
	return latinAliasByCanonical[canonical]
}

var canonicalByKey = func() map[string]string {
	out := make(map[string]string)
	for _, group := range aliasGroups {
		canonical := strings.TrimSpace(group.canonical)
		for _, alias := range append([]string{canonical}, group.aliases...) {
			if key := looseKey(alias); key != "" {
				out[key] = canonical
			}
		}
	}
	return out
}()

var hanVariants = map[rune]rune{
	'張': '张', '學': '学', '劉': '刘', '陳': '陈', '楊': '杨', '黃': '黄',
	'趙': '赵', '吳': '吴', '鄭': '郑', '謝': '谢', '鐘': '钟', '鍾': '钟',
	'鄧': '邓', '許': '许', '羅': '罗', '葉': '叶', '蘇': '苏', '賈': '贾',
	'盧': '卢', '馬': '马', '龍': '龙', '鳳': '凤', '傑': '杰', '倫': '伦',
	'華': '华', '語': '语', '樂': '乐', '愛': '爱', '願': '愿', '後': '后',
	'間': '间', '觸': '触', '電': '电', '搖': '摇', '時': '时', '說': '说',
	'會': '会', '來': '来', '為': '为', '無': '无', '與': '与', '這': '这',
	'過': '过', '還': '还', '將': '将', '對': '对', '萬': '万', '歲': '岁',
	'長': '长', '場': '场', '飛': '飞', '車': '车', '門': '门', '風': '风',
	'雲': '云', '見': '见', '實': '实', '現': '现', '開': '开', '關': '关',
	'發': '发', '頭': '头', '體': '体', '聽': '听', '讀': '读', '書': '书',
	'畫': '画', '數': '数', '當': '当', '樣': '样', '讓': '让', '從': '从',
}

// Canonical returns the reviewed display spelling for a known alias, or the
// original text when no identity evidence exists.
func Canonical(value string) string {
	value = strings.TrimSpace(norm.NFKC.String(value))
	if value == "" {
		return ""
	}
	if canonical, ok := canonicalByKey[looseKey(value)]; ok {
		return canonical
	}
	if hanNameOnly(value) {
		return simplifyHan(value)
	}
	return value
}

// Key is the stable grouping key. Callers keep the original credit as an
// alias/display value.
func Key(value string) string {
	return looseKey(Canonical(value))
}

// Same reports whether two single-artist credits are equivalent.
func Same(left, right string) bool {
	leftKey, rightKey := Key(left), Key(right)
	return leftKey != "" && leftKey == rightKey
}

func looseKey(value string) string {
	value = strings.ToLower(mediatextnorm.SimplifyHan(norm.NFKC.String(strings.TrimSpace(value))))
	var out strings.Builder
	for _, r := range value {
		if simplified, ok := hanVariants[r]; ok {
			r = simplified
		}
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			out.WriteRune(r)
		}
	}
	return out.String()
}

func hanNameOnly(value string) bool {
	seen := false
	for _, r := range value {
		switch {
		case unicode.Is(unicode.Han, r):
			seen = true
		case unicode.IsSpace(r):
		default:
			return false
		}
	}
	return seen
}

func simplifyHan(value string) string {
	return strings.Map(func(r rune) rune {
		if simplified, ok := hanVariants[r]; ok {
			return simplified
		}
		return r
	}, value)
}
