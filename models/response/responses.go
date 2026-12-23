package response

import (
	"encoding/json"
	"strings"

	"github.com/miukyo/innertubex/models"
)

const (
	MaxTranscriptActions   = 64
	MaxTranscriptCueGroups = 20_000
	MaxTranscriptCues      = 64
)

type BrowseResponse struct {
	Contents                    *BrowseContents             `json:"contents,omitempty"`
	ContinuationContents        *BrowseContinuationContents `json:"continuationContents,omitempty"`
	Header                      *BrowseHeader               `json:"header,omitempty"`
	Microformat                 json.RawMessage             `json:"microformat,omitempty"`
	OnResponseReceivedActions   json.RawMessage             `json:"onResponseReceivedActions,omitempty"`
	OnResponseReceivedCommands  json.RawMessage             `json:"onResponseReceivedCommands,omitempty"`
	OnResponseReceivedEndpoints json.RawMessage             `json:"onResponseReceivedEndpoints,omitempty"`
	Background                  json.RawMessage             `json:"background,omitempty"`
	ResponseContext             json.RawMessage             `json:"responseContext,omitempty"`
}

type BrowseContents struct {
	SingleColumnBrowseResultsRenderer json.RawMessage `json:"singleColumnBrowseResultsRenderer,omitempty"`
	SectionListRenderer               json.RawMessage `json:"sectionListRenderer,omitempty"`
	TwoColumnBrowseResultsRenderer    json.RawMessage `json:"twoColumnBrowseResultsRenderer,omitempty"`
}

type BrowseContinuationContents struct {
	SectionListContinuation        json.RawMessage `json:"sectionListContinuation,omitempty"`
	MusicPlaylistShelfContinuation json.RawMessage `json:"musicPlaylistShelfContinuation,omitempty"`
	GridContinuation               json.RawMessage `json:"gridContinuation,omitempty"`
	MusicShelfContinuation         json.RawMessage `json:"musicShelfContinuation,omitempty"`
}

type BrowseHeader struct {
	MusicImmersiveHeaderRenderer              json.RawMessage `json:"musicImmersiveHeaderRenderer,omitempty"`
	MusicDetailHeaderRenderer                 json.RawMessage `json:"musicDetailHeaderRenderer,omitempty"`
	MusicEditablePlaylistDetailHeaderRenderer json.RawMessage `json:"musicEditablePlaylistDetailHeaderRenderer,omitempty"`
	MusicResponsiveHeaderRenderer             json.RawMessage `json:"musicResponsiveHeaderRenderer,omitempty"`
	MusicVisualHeaderRenderer                 json.RawMessage `json:"musicVisualHeaderRenderer,omitempty"`
	MusicHeaderRenderer                       json.RawMessage `json:"musicHeaderRenderer,omitempty"`
}

type NextResponse struct {
	Contents             *NextContents             `json:"contents,omitempty"`
	ContinuationContents *NextContinuationContents `json:"continuationContents,omitempty"`
}

type NextContents struct {
	SingleColumnMusicWatchNextResultsRenderer json.RawMessage `json:"singleColumnMusicWatchNextResultsRenderer,omitempty"`
	TwoColumnWatchNextResults                 json.RawMessage `json:"twoColumnWatchNextResults,omitempty"`
}

type NextContinuationContents struct {
	PlaylistPanelContinuation json.RawMessage `json:"playlistPanelContinuation,omitempty"`
}

type SearchResponse struct {
	Contents             *SearchContents             `json:"contents,omitempty"`
	ContinuationContents *SearchContinuationContents `json:"continuationContents,omitempty"`
}

type SearchContents struct {
	TabbedSearchResultsRenderer json.RawMessage `json:"tabbedSearchResultsRenderer,omitempty"`
	SectionListRenderer         json.RawMessage `json:"sectionListRenderer,omitempty"`
}

type SearchContinuationContents struct {
	MusicShelfContinuation json.RawMessage `json:"musicShelfContinuation,omitempty"`
}

type GetQueueResponse struct {
	QueueDatas []QueueData `json:"queueDatas,omitempty"`
}

type QueueData struct {
	Content json.RawMessage `json:"content,omitempty"`
}

type GetSearchSuggestionsResponse struct {
	Contents []json.RawMessage `json:"contents,omitempty"`
}

type CreatePlaylistResponse struct {
	PlaylistID string `json:"playlistId"`
}

type ImageUploadResponse struct {
	EncryptedBlobID string `json:"encryptedBlobId"`
}

type GetTranscriptResponse struct {
	Actions []TranscriptAction `json:"actions,omitempty"`
}

func (r *GetTranscriptResponse) UnmarshalJSON(data []byte) error {
	var raw struct {
		Actions json.RawMessage `json:"actions"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	if len(raw.Actions) > 0 {
		actions, err := models.UnmarshalBoundedSlice[TranscriptAction](raw.Actions, MaxTranscriptActions)
		if err != nil {
			return err
		}
		r.Actions = actions
	}
	return nil
}

type TranscriptAction struct {
	UpdateEngagementPanelAction *UpdateEngagementPanelAction `json:"updateEngagementPanelAction,omitempty"`
}

type UpdateEngagementPanelAction struct {
	Content *TranscriptActionContent `json:"content,omitempty"`
}

type TranscriptActionContent struct {
	TranscriptRenderer *TranscriptRenderer `json:"transcriptRenderer,omitempty"`
}

type TranscriptRenderer struct {
	Body *TranscriptBody `json:"body,omitempty"`
}

type TranscriptBody struct {
	TranscriptBodyRenderer *TranscriptBodyRenderer `json:"transcriptBodyRenderer,omitempty"`
}

type TranscriptBodyRenderer struct {
	CueGroups []TranscriptCueGroup `json:"cueGroups,omitempty"`
}

func (r *TranscriptBodyRenderer) UnmarshalJSON(data []byte) error {
	var raw struct {
		CueGroups json.RawMessage `json:"cueGroups"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	if len(raw.CueGroups) > 0 {
		groups, err := models.UnmarshalBoundedSlice[TranscriptCueGroup](raw.CueGroups, MaxTranscriptCueGroups)
		if err != nil {
			return err
		}
		r.CueGroups = groups
	}
	return nil
}

type TranscriptCueGroup struct {
	TranscriptCueGroupRenderer *TranscriptCueGroupRenderer `json:"transcriptCueGroupRenderer,omitempty"`
}

type TranscriptCueGroupRenderer struct {
	Cues []TranscriptCueEntry `json:"cues,omitempty"`
}

func (r *TranscriptCueGroupRenderer) UnmarshalJSON(data []byte) error {
	var raw struct {
		Cues json.RawMessage `json:"cues"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	if len(raw.Cues) > 0 {
		cues, err := models.UnmarshalBoundedSlice[TranscriptCueEntry](raw.Cues, MaxTranscriptCues)
		if err != nil {
			return err
		}
		r.Cues = cues
	}
	return nil
}

type TranscriptCueEntry struct {
	TranscriptCueRenderer *TranscriptCueRenderer `json:"transcriptCueRenderer,omitempty"`
}

type TranscriptCueRenderer struct {
	Cue           *TranscriptSimpleText `json:"cue,omitempty"`
	StartOffsetMs *int64                `json:"startOffsetMs,omitempty"`
	DurationMs    *int64                `json:"durationMs,omitempty"`
}

func (r *TranscriptCueRenderer) UnmarshalJSON(data []byte) error {
	var raw struct {
		Cue           *TranscriptSimpleText `json:"cue"`
		StartOffsetMs *models.FlexInt64     `json:"startOffsetMs"`
		DurationMs    *models.FlexInt64     `json:"durationMs"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	r.Cue = raw.Cue
	if raw.StartOffsetMs != nil {
		v := int64(*raw.StartOffsetMs)
		r.StartOffsetMs = &v
	}
	if raw.DurationMs != nil {
		v := int64(*raw.DurationMs)
		r.DurationMs = &v
	}
	return nil
}

type TranscriptSimpleText struct {
	SimpleText string `json:"simpleText"`
}

type AccountMenuResponse struct {
	Actions []AccountMenuAction `json:"actions,omitempty"`
}

type AccountMenuAction struct {
	OpenPopupAction *OpenPopupAction `json:"openPopupAction,omitempty"`
}

type OpenPopupAction struct {
	Popup *AccountMenuPopup `json:"popup,omitempty"`
}

type AccountMenuPopup struct {
	MultiPageMenuRenderer *AccountMenuMultiPageRenderer `json:"multiPageMenuRenderer,omitempty"`
}

type AccountMenuMultiPageRenderer struct {
	Header *AccountMenuHeader `json:"header,omitempty"`
}

type AccountMenuHeader struct {
	ActiveAccountHeaderRenderer *ActiveAccountHeaderRenderer `json:"activeAccountHeaderRenderer,omitempty"`
}

type ActiveAccountHeaderRenderer struct {
	AccountName   *models.Runs       `json:"accountName,omitempty"`
	Email         *models.Runs       `json:"email,omitempty"`
	ChannelHandle *models.Runs       `json:"channelHandle,omitempty"`
	AccountPhoto  *models.Thumbnails `json:"accountPhoto,omitempty"`
}

func (h *ActiveAccountHeaderRenderer) ToAccountInfo() models.AccountInfo {
	name := "Unknown"
	if h.AccountName != nil && len(h.AccountName.Runs) > 0 {
		name = h.AccountName.Runs[0].Text
	}
	email := firstRunText(h.Email)
	handle := firstRunText(h.ChannelHandle)
	thumb := lastThumbURL(h.AccountPhoto)
	return models.AccountInfo{
		Name:          name,
		Email:         email,
		ChannelHandle: handle,
		ThumbnailURL:  thumb,
	}
}

type AccountsListResponse struct {
	Actions []AccountsListAction `json:"actions,omitempty"`
}

type Account struct {
	Name          string
	Byline        string
	ChannelHandle string
	ThumbnailURL  string
	IsSelected    bool
	SigninURL     string
	PageID        string
	DataSyncID    string
}

func (a Account) DisplayName() string {
	if strings.TrimSpace(a.Name) != "" {
		return a.Name
	}
	if a.ChannelHandle != "" {
		return a.ChannelHandle
	}
	if a.Byline != "" {
		return a.Byline
	}
	return "Account"
}

func (r *AccountsListResponse) ExtractAccounts() []Account {
	if r == nil {
		return nil
	}
	var accounts []Account
	for _, action := range r.Actions {
		if action.GetMultiPageMenuAction != nil &&
			action.GetMultiPageMenuAction.Menu != nil &&
			action.GetMultiPageMenuAction.Menu.MultiPageMenuRenderer != nil {
			for _, section := range action.GetMultiPageMenuAction.Menu.MultiPageMenuRenderer.Sections {
				if section.AccountSectionListRenderer == nil {
					continue
				}
				for _, itemSection := range section.AccountSectionListRenderer.Contents {
					if itemSection.AccountItemSectionRenderer == nil {
						continue
					}
					for _, content := range itemSection.AccountItemSectionRenderer.Contents {
						if content.AccountItem != nil {
							accounts = append(accounts, content.AccountItem.toAccount())
						}
					}
				}
			}
		}
		if action.UpdateChannelSwitcherPageAction != nil &&
			action.UpdateChannelSwitcherPageAction.Page != nil &&
			action.UpdateChannelSwitcherPageAction.Page.ChannelSwitcherPageRenderer != nil {
			for _, content := range action.UpdateChannelSwitcherPageAction.Page.ChannelSwitcherPageRenderer.Contents {
				if content.AccountItemRenderer != nil {
					accounts = append(accounts, content.AccountItemRenderer.toAccount())
				}
			}
		}
	}
	return accounts
}

type AccountsListAction struct {
	GetMultiPageMenuAction          *GetMultiPageMenuAction          `json:"getMultiPageMenuAction,omitempty"`
	UpdateChannelSwitcherPageAction *UpdateChannelSwitcherPageAction `json:"updateChannelSwitcherPageAction,omitempty"`
}

type GetMultiPageMenuAction struct {
	Menu *MultiPageMenu `json:"menu,omitempty"`
}

type MultiPageMenu struct {
	MultiPageMenuRenderer *MultiPageMenuRenderer `json:"multiPageMenuRenderer,omitempty"`
}

type MultiPageMenuRenderer struct {
	Sections []MenuSection `json:"sections,omitempty"`
}

type MenuSection struct {
	AccountSectionListRenderer *AccountSectionListRenderer `json:"accountSectionListRenderer,omitempty"`
}

type AccountSectionListRenderer struct {
	Header   *AccountSectionHeader `json:"header,omitempty"`
	Contents []AccountItemSection  `json:"contents,omitempty"`
}

type AccountSectionHeader struct {
	GoogleAccountHeaderRenderer *GoogleAccountHeaderRenderer `json:"googleAccountHeaderRenderer,omitempty"`
}

type GoogleAccountHeaderRenderer struct {
	Name  *models.Runs `json:"name,omitempty"`
	Email *models.Runs `json:"email,omitempty"`
}

type AccountItemSection struct {
	AccountItemSectionRenderer *AccountItemSectionRenderer `json:"accountItemSectionRenderer,omitempty"`
}

type AccountItemSectionRenderer struct {
	Contents []AccountItemContent `json:"contents,omitempty"`
}

type AccountItemContent struct {
	AccountItem *AccountItem `json:"accountItem,omitempty"`
}

type UpdateChannelSwitcherPageAction struct {
	Page *ChannelSwitcherPage `json:"page,omitempty"`
}

type ChannelSwitcherPage struct {
	ChannelSwitcherPageRenderer *ChannelSwitcherPageRenderer `json:"channelSwitcherPageRenderer,omitempty"`
}

type ChannelSwitcherPageRenderer struct {
	Contents []PageAccountItemContent `json:"contents,omitempty"`
}

type PageAccountItemContent struct {
	AccountItemRenderer *AccountItem `json:"accountItemRenderer,omitempty"`
}

type AccountItem struct {
	AccountName     *models.Runs               `json:"accountName,omitempty"`
	AccountByline   *models.Runs               `json:"accountByline,omitempty"`
	ChannelHandle   *models.Runs               `json:"channelHandle,omitempty"`
	AccountPhoto    *models.Thumbnails         `json:"accountPhoto,omitempty"`
	IsSelected      bool                       `json:"isSelected"`
	ServiceEndpoint *AccountItemServiceEndpoint `json:"serviceEndpoint,omitempty"`
}

type AccountItemServiceEndpoint struct {
	SelectActiveIdentityEndpoint *SelectActiveIdentityEndpoint `json:"selectActiveIdentityEndpoint,omitempty"`
}

type SelectActiveIdentityEndpoint struct {
	SupportedTokens []SupportedToken `json:"supportedTokens,omitempty"`
}

type SupportedToken struct {
	AccountSigninToken *AccountSigninToken `json:"accountSigninToken,omitempty"`
	PageIDToken        *PageIDToken        `json:"pageIdToken,omitempty"`
	DatasyncIDToken    *DatasyncIDToken    `json:"datasyncIdToken,omitempty"`
}

type AccountSigninToken struct {
	SigninURL string `json:"signinUrl,omitempty"`
}

type PageIDToken struct {
	PageID string `json:"pageId,omitempty"`
}

type DatasyncIDToken struct {
	DatasyncIDToken string `json:"datasyncIdToken,omitempty"`
}

func (a *AccountItem) toAccount() Account {
	var signinURL, pageID, dataSyncID string
	if a.ServiceEndpoint != nil && a.ServiceEndpoint.SelectActiveIdentityEndpoint != nil {
		for _, tok := range a.ServiceEndpoint.SelectActiveIdentityEndpoint.SupportedTokens {
			if signinURL == "" && tok.AccountSigninToken != nil && tok.AccountSigninToken.SigninURL != "" {
				signinURL = tok.AccountSigninToken.SigninURL
			}
			if pageID == "" && tok.PageIDToken != nil && tok.PageIDToken.PageID != "" {
				pageID = tok.PageIDToken.PageID
			}
			if dataSyncID == "" && tok.DatasyncIDToken != nil && tok.DatasyncIDToken.DatasyncIDToken != "" {
				dataSyncID = tok.DatasyncIDToken.DatasyncIDToken
			}
		}
	}
	return Account{
		Name:          firstRunText(a.AccountName),
		Byline:        firstRunText(a.AccountByline),
		ChannelHandle: firstRunText(a.ChannelHandle),
		ThumbnailURL:  lastThumbURL(a.AccountPhoto),
		IsSelected:    a.IsSelected,
		SigninURL:     signinURL,
		PageID:        pageID,
		DataSyncID:    dataSyncID,
	}
}

func firstRunText(r *models.Runs) string {
	if r == nil || len(r.Runs) == 0 {
		return ""
	}
	return r.Runs[0].Text
}

func lastThumbURL(t *models.Thumbnails) string {
	if t == nil || len(t.Thumbnails) == 0 {
		return ""
	}
	return t.Thumbnails[len(t.Thumbnails)-1].URL
}
