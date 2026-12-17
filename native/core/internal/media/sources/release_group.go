package sources

// PageInfo 保留上游的分页证据。缺少总数或偏移时不能证明列表完整。
type PageInfo struct {
	Query    string `json:"query"`
	Count    *int   `json:"count"`
	Offset   *int   `json:"offset"`
	Limit    int    `json:"limit"`
	Returned int    `json:"returned"`
	Complete bool   `json:"complete"`
}

type ReleaseGroupSearch struct {
	Title, Artist, ArtistID string
	Offset                  int
}

type ReleaseGroupSummary struct {
	ID, Title string
	Artists   []Credit
}

type ReleaseGroupPage struct {
	PageInfo
	Items []ReleaseGroupSummary
}

type ReleaseGroupDetails struct {
	ID, Title string
	Editions  []Release
	Complete  bool
}
