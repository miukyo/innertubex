package body

import (
	"github.com/miukyo/innertubex/models"
)

type AccountMenuBody struct {
	Context models.Context `json:"context"`
}

type AccountsListBody struct {
	Context          models.Context `json:"context"`
	RequestType      string         `json:"requestType"`
	CallCircumstance string         `json:"callCircumstance"`
}

type BrowseBody struct {
	Context      models.Context `json:"context"`
	BrowseID     string         `json:"browseId,omitempty"`
	Params       string         `json:"params,omitempty"`
	Continuation string         `json:"continuation,omitempty"`
}

type CreateCommentBody struct {
	Context             models.Context `json:"context"`
	CommentText         string         `json:"commentText"`
	CreateCommentParams string         `json:"createCommentParams"`
}

type CreateCommentReplyBody struct {
	Context           models.Context `json:"context"`
	CommentText       string         `json:"commentText"`
	CreateReplyParams string         `json:"createReplyParams"`
}

type CreatePlaylistBody struct {
	Context       models.Context `json:"context"`
	Title         string         `json:"title"`
	PrivacyStatus string         `json:"privacyStatus"`
	VideoIDs      []string       `json:"videoIds,omitempty"`
}

type DeletePrivatelyOwnedEntityBody struct {
	Context  models.Context `json:"context"`
	EntityID string         `json:"entityId"`
}

type EditPlaylistBody struct {
	Context    models.Context   `json:"context"`
	PlaylistID string           `json:"playlistId"`
	Actions    []map[string]any `json:"actions"`
}

func AddVideoAction(addedVideoID string) map[string]any {
	return map[string]any{
		"action":       "ACTION_ADD_VIDEO",
		"addedVideoId": addedVideoID,
	}
}

func AddPlaylistAction(addedFullListID string) map[string]any {
	return map[string]any{
		"action":          "ACTION_ADD_PLAYLIST",
		"addedFullListId": addedFullListID,
	}
}

// MoveVideoAction explicitly includes movedSetVideoIdSuccessor even when nil.
func MoveVideoAction(setVideoID string, movedSetVideoIDSuccessor *string) map[string]any {
	var succ any
	if movedSetVideoIDSuccessor != nil {
		succ = *movedSetVideoIDSuccessor
	}
	return map[string]any{
		"action":                   "ACTION_MOVE_VIDEO_BEFORE",
		"setVideoId":               setVideoID,
		"movedSetVideoIdSuccessor": succ,
	}
}

func RemoveVideoAction(setVideoID, removedVideoID string) map[string]any {
	return map[string]any{
		"action":         "ACTION_REMOVE_VIDEO",
		"setVideoId":     setVideoID,
		"removedVideoId": removedVideoID,
	}
}

func RenamePlaylistAction(playlistName string) map[string]any {
	return map[string]any{
		"action":       "ACTION_SET_PLAYLIST_NAME",
		"playlistName": playlistName,
	}
}

func SetPlaylistDescriptionAction(playlistDescription string) map[string]any {
	return map[string]any{
		"action":              "ACTION_SET_PLAYLIST_DESCRIPTION",
		"playlistDescription": playlistDescription,
	}
}

func SetCustomThumbnailAction(encryptedBlobID string) map[string]any {
	return map[string]any{
		"action": "ACTION_SET_CUSTOM_THUMBNAIL",
		"addedCustomThumbnail": map[string]any{
			"playlistScottyEncryptedBlobId": encryptedBlobID,
		},
	}
}

func RemoveCustomThumbnailAction() map[string]any {
	return map[string]any{
		"action": "ACTION_REMOVE_CUSTOM_THUMBNAIL",
	}
}

type FeedbackBody struct {
	Context                     models.Context `json:"context"`
	FeedbackTokens              []string       `json:"feedbackTokens"`
	IsFeedbackTokenUnencrypted  bool           `json:"isFeedbackTokenUnencrypted"`
	ShouldMerge                 bool           `json:"shouldMerge"`
}

type GetQueueBody struct {
	Context    models.Context `json:"context"`
	VideoIDs   []string       `json:"videoIds,omitempty"`
	PlaylistID string         `json:"playlistId,omitempty"`
}

type GetSearchSuggestionsBody struct {
	Context models.Context `json:"context"`
	Input   string         `json:"input"`
}

type GetTranscriptBody struct {
	Context models.Context `json:"context"`
	Params  string         `json:"params"`
}

type LikeBody struct {
	Context models.Context `json:"context"`
	Target  LikeTarget     `json:"target"`
}

type LikeTarget struct {
	VideoID    string `json:"videoId,omitempty"`
	PlaylistID string `json:"playlistId,omitempty"`
}

func VideoLikeTarget(videoID string) LikeTarget {
	return LikeTarget{VideoID: videoID}
}

func PlaylistLikeTarget(playlistID string) LikeTarget {
	return LikeTarget{PlaylistID: playlistID}
}

type NextBody struct {
	Context            models.Context `json:"context"`
	VideoID            string         `json:"videoId,omitempty"`
	PlaylistID         string         `json:"playlistId,omitempty"`
	PlaylistSetVideoID string         `json:"playlistSetVideoId,omitempty"`
	Index              *int           `json:"index,omitempty"`
	Params             string         `json:"params,omitempty"`
	Continuation       string         `json:"continuation,omitempty"`
	ContentCheckOK     bool           `json:"contentCheckOk"`
	RacyCheckOK        bool           `json:"racyCheckOk"`
}

type PerformCommentActionBody struct {
	Context models.Context `json:"context"`
	Actions []string       `json:"actions"`
}

type PlayerBody struct {
	Context                    models.Context              `json:"context"`
	VideoID                    string                      `json:"videoId"`
	PlaylistID                 string                      `json:"playlistId,omitempty"`
	PlaybackContext            *PlaybackContext            `json:"playbackContext,omitempty"`
	ThirdParty                 *PlayerThirdParty           `json:"thirdParty,omitempty"`
	ServiceIntegrityDimensions *ServiceIntegrityDimensions `json:"serviceIntegrityDimensions,omitempty"`
	ContentCheckOK             bool                        `json:"contentCheckOk"`
	RacyCheckOK                bool                        `json:"racyCheckOk"`
	VideoCheckOK               *bool                       `json:"videoCheckOk,omitempty"`
}

type PlaybackContext struct {
	ContentPlaybackContext ContentPlaybackContext `json:"contentPlaybackContext"`
}

type ContentPlaybackContext struct {
	HTML5Preference    string `json:"html5Preference,omitempty"`
	SignatureTimestamp *int   `json:"signatureTimestamp,omitempty"`
	EncryptedHostFlags string `json:"encryptedHostFlags,omitempty"`
}

type ServiceIntegrityDimensions struct {
	PoToken string `json:"poToken"`
}

type PlayerThirdParty struct {
	EmbedURL string `json:"embedUrl"`
}

type PlaylistDeleteBody struct {
	Context    models.Context `json:"context"`
	PlaylistID string         `json:"playlistId"`
}

type ResolveURLBody struct {
	Context models.Context `json:"context"`
	URL     string         `json:"url"`
}

type SearchBody struct {
	Context models.Context `json:"context"`
	Query   string         `json:"query,omitempty"`
	Params  string         `json:"params,omitempty"`
}

type SubscribeBody struct {
	Context    models.Context `json:"context"`
	ChannelIDs []string       `json:"channelIds"`
	Params     string         `json:"params,omitempty"`
}
