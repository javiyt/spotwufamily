package catalogsync

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/javiyt/spotwufamily/internal/domain/catalog"
)

type CatalogStore interface {
	Load(context.Context, string) (catalog.EditorialCatalog, error)
}

type Fetcher interface {
	GetArtist(context.Context, string) (catalog.ArtistCandidate, error)
	GetArtistAlbums(context.Context, string, []string) ([]catalog.Release, error)
	GetAlbum(context.Context, string) (catalog.Release, error)
	GetAlbumTracks(context.Context, string) ([]catalog.Track, error)
}

type Repository interface {
	SaveConfiguredArtists(context.Context, []catalog.Artist) error
	FindResumableSyncRun(context.Context, SyncRun) (ResumableSyncRun, bool, error)
	LastArtistSyncCheckpoint(context.Context, catalog.Artist, SyncRun) (time.Time, string, bool, error)
	BeginSyncRun(context.Context, SyncRun) (int64, error)
	FinishSyncRun(context.Context, int64, string, SyncStats) error
	SaveArtistCatalog(context.Context, int64, catalog.Artist, catalog.ArtistCandidate, []catalog.ReleaseTracks, time.Time) (SyncStats, error)
	SaveArtistSyncCheckpoint(context.Context, int64, catalog.Artist, string, SyncStats, time.Time) error
}

// CatalogSeeder is optionally implemented by a Repository that can make the
// configured artists mirror the whole catalog (deactivating the artists the
// catalog no longer lists). A sync always passes the whole catalog.
type CatalogSeeder interface {
	SeedCatalog(context.Context, []catalog.Artist) error
}

func seedConfiguredArtists(ctx context.Context, repo Repository, artists []catalog.Artist) error {
	if seeder, ok := repo.(CatalogSeeder); ok {
		return seeder.SeedCatalog(ctx, artists)
	}
	return repo.SaveConfiguredArtists(ctx, artists)
}

type Clock interface {
	Now() time.Time
}

type SystemClock struct{}

func (SystemClock) Now() time.Time {
	return time.Now().UTC()
}

type SyncCatalog struct {
	store      CatalogStore
	fetcher    Fetcher
	repository Repository
	clock      Clock
}

func NewSyncCatalog(store CatalogStore, fetcher Fetcher, repository Repository, clock Clock) SyncCatalog {
	if clock == nil {
		clock = SystemClock{}
	}

	return SyncCatalog{store: store, fetcher: fetcher, repository: repository, clock: clock}
}

type Options struct {
	CatalogPath string
	ArtistSlug  string
	Market      string
	Full        bool
	DryRun      bool
	Resume      bool
	Progress    func(ProgressEvent)
}

type SyncRun struct {
	StartedAt time.Time
	Market    string
	Full      bool
}

type ResumableSyncRun struct {
	ID                        int64
	CompletedArtistSpotifyIDs map[string]string
}

type Report struct {
	DryRun              bool
	ArtistsPlanned      int
	ArtistsProcessed    int
	ArtistsSkipped      int
	ArtistsFreshSkipped int
	ArtistsResumed      int
	ArtistsFailed       int
	RunID               int64
	ResumedRunID        int64
	Stats               SyncStats
	Errors              []ArtistError
}

type ArtistError struct {
	Slug string
	Err  error
}

type PartialSyncError struct {
	Err error
}

func (e *PartialSyncError) Error() string {
	if e == nil || e.Err == nil {
		return "sync aborted after Spotify rate limit; progress saved as partial run"
	}

	return fmt.Sprintf("sync aborted after Spotify rate limit; progress saved as partial run: %v", e.Err)
}

func (e *PartialSyncError) Unwrap() error {
	if e == nil {
		return nil
	}

	return e.Err
}

// ArtistSyncsFailedError reports a run that finished but could not sync some
// artists; their errors are in Report.Errors.
type ArtistSyncsFailedError struct {
	Count int
}

func (e *ArtistSyncsFailedError) Error() string {
	return fmt.Sprintf("%d artist syncs failed", e.Count)
}

type ProgressEvent struct {
	Stage           ProgressStage
	ArtistSlug      string
	ArtistName      string
	SpotifyID       string
	ReleaseID       string
	ReleaseName     string
	ArtistIndex     int
	ArtistTotal     int
	SpotifyIDIndex  int
	SpotifyIDTotal  int
	ReleaseIndex    int
	ReleaseTotal    int
	ConfiguredCount int
	RunID           int64
	Stats           SyncStats
	Err             error
}

type ProgressStage string

const (
	artistSyncFreshness = 14 * 24 * time.Hour

	ProgressCatalogLoaded   ProgressStage = "catalog_loaded"
	ProgressConfiguredSaved ProgressStage = "configured_saved"
	ProgressRunResumed      ProgressStage = "run_resumed"
	ProgressRunStarted      ProgressStage = "run_started"
	ProgressArtistStarted   ProgressStage = "artist_started"
	ProgressSpotifyStarted  ProgressStage = "spotify_started"
	ProgressReleasesFetched ProgressStage = "releases_fetched"
	ProgressReleaseStarted  ProgressStage = "release_started"
	ProgressSpotifySaved    ProgressStage = "spotify_saved"
	ProgressArtistFinished  ProgressStage = "artist_finished"
	ProgressArtistFailed    ProgressStage = "artist_failed"
	ProgressRunFinished     ProgressStage = "run_finished"
)

type SyncStats struct {
	ConfiguredArtistsUpserted int
	SpotifyArtistsUpserted    int
	AlbumsUpserted            int
	TracksUpserted            int
	AlbumArtistsUpserted      int
	TrackArtistsUpserted      int
	AlbumTracksUpserted       int
	ArtistAlbumsUpserted      int
	ArtistTracksUpserted      int
	ImagesUpserted            int
	ExternalURLsUpserted      int
	CopyrightsUpserted        int
}

func (s SyncStats) Add(other SyncStats) SyncStats {
	s.ConfiguredArtistsUpserted += other.ConfiguredArtistsUpserted
	s.SpotifyArtistsUpserted += other.SpotifyArtistsUpserted
	s.AlbumsUpserted += other.AlbumsUpserted
	s.TracksUpserted += other.TracksUpserted
	s.AlbumArtistsUpserted += other.AlbumArtistsUpserted
	s.TrackArtistsUpserted += other.TrackArtistsUpserted
	s.AlbumTracksUpserted += other.AlbumTracksUpserted
	s.ArtistAlbumsUpserted += other.ArtistAlbumsUpserted
	s.ArtistTracksUpserted += other.ArtistTracksUpserted
	s.ImagesUpserted += other.ImagesUpserted
	s.ExternalURLsUpserted += other.ExternalURLsUpserted
	s.CopyrightsUpserted += other.CopyrightsUpserted

	return s
}

func (s SyncCatalog) Run(ctx context.Context, options Options) (Report, error) {
	editorialCatalog, err := s.store.Load(ctx, options.CatalogPath)
	if err != nil {
		return Report{}, fmt.Errorf("load artist catalog: %w", err)
	}
	if issues := catalog.ValidateEditorialCatalog(editorialCatalog); len(issues) > 0 {
		return Report{}, fmt.Errorf("artist catalog is invalid: %s", issues[0].Error())
	}

	eligibleArtists := enabledArtists(editorialCatalog.Artists, options.ArtistSlug, editorialCatalog.ProfileSyncPolicy)
	report := Report{DryRun: options.DryRun, ArtistsPlanned: len(eligibleArtists)}
	progress(options.Progress, ProgressEvent{Stage: ProgressCatalogLoaded, ArtistTotal: len(eligibleArtists), ConfiguredCount: len(editorialCatalog.Artists)})
	if options.ArtistSlug != "" && len(eligibleArtists) == 0 {
		return report, fmt.Errorf("enabled artist %q not found", options.ArtistSlug)
	}
	if options.DryRun {
		return report, nil
	}

	if err := seedConfiguredArtists(ctx, s.repository, editorialCatalog.Artists); err != nil {
		return report, fmt.Errorf("save configured artists: %w", err)
	}
	report.Stats.ConfiguredArtistsUpserted = len(editorialCatalog.Artists)
	progress(options.Progress, ProgressEvent{Stage: ProgressConfiguredSaved, ConfiguredCount: len(editorialCatalog.Artists)})

	syncRun := SyncRun{
		StartedAt: s.clock.Now(),
		Market:    marketOrDefault(options.Market),
		Full:      options.Full,
	}

	artists := eligibleArtists
	if options.Resume {
		resumableRun, ok, err := s.repository.FindResumableSyncRun(ctx, syncRun)
		if err != nil {
			return report, fmt.Errorf("find resumable sync run: %w", err)
		}
		if ok {
			artists, report.ArtistsResumed = filterResumedArtists(eligibleArtists, resumableRun.CompletedArtistSpotifyIDs)
			report.ResumedRunID = resumableRun.ID
			report.ArtistsPlanned = len(artists)
			progress(options.Progress, ProgressEvent{Stage: ProgressRunResumed, RunID: resumableRun.ID, ArtistTotal: len(artists)})
		}
	}
	if !options.Full {
		var freshSkipped int
		artists, freshSkipped, err = s.filterFreshArtists(ctx, artists, syncRun)
		if err != nil {
			return report, err
		}
		report.ArtistsFreshSkipped = freshSkipped
		report.ArtistsSkipped += freshSkipped
		report.ArtistsPlanned = len(artists)
	}
	if len(artists) == 0 {
		report.ArtistsSkipped += len(editorialCatalog.Artists) - len(eligibleArtists)
		return report, nil
	}

	runID, err := s.repository.BeginSyncRun(ctx, syncRun)
	if err != nil {
		return report, fmt.Errorf("begin sync run: %w", err)
	}
	report.RunID = runID
	progress(options.Progress, ProgressEvent{Stage: ProgressRunStarted, RunID: runID})

	var abortErr, cancelErr error
	for index, configuredArtist := range artists {
		// A cancelled run stops between artists: completed artists keep
		// their checkpoints and the run is finished as partial below.
		if err := ctx.Err(); err != nil {
			cancelErr = err
			break
		}
		event := ProgressEvent{
			Stage:       ProgressArtistStarted,
			ArtistSlug:  configuredArtist.Slug,
			ArtistName:  configuredArtist.Name,
			ArtistIndex: index + 1,
			ArtistTotal: len(artists),
		}
		progress(options.Progress, event)
		artistStats, err := s.syncArtist(ctx, runID, configuredArtist, event, options.Progress)
		if err != nil {
			report.ArtistsFailed++
			report.Errors = append(report.Errors, ArtistError{Slug: configuredArtist.Slug, Err: err})
			event.Stage = ProgressArtistFailed
			event.Err = err
			progress(options.Progress, event)
			if shouldAbortSync(err) {
				abortErr = err
				break
			}
			continue
		}
		if err := s.repository.SaveArtistSyncCheckpoint(ctx, runID, configuredArtist, "completed", artistStats, s.clock.Now()); err != nil {
			report.ArtistsFailed++
			checkpointErr := fmt.Errorf("save artist sync checkpoint: %w", err)
			report.Errors = append(report.Errors, ArtistError{Slug: configuredArtist.Slug, Err: checkpointErr})
			event.Stage = ProgressArtistFailed
			event.Err = checkpointErr
			progress(options.Progress, event)
			continue
		}
		report.ArtistsProcessed++
		report.Stats = report.Stats.Add(artistStats)
		event.Stage = ProgressArtistFinished
		event.Stats = artistStats
		progress(options.Progress, event)
	}
	report.ArtistsSkipped += len(editorialCatalog.Artists) - len(eligibleArtists)

	if cancelErr == nil {
		cancelErr = ctx.Err()
	}

	status := "success"
	if report.ArtistsFailed > 0 || cancelErr != nil {
		status = "partial"
	}
	// The run record is finished even after a cancel, so a resume (and the
	// freshness skip) sees the artists completed before it.
	if err := s.repository.FinishSyncRun(context.WithoutCancel(ctx), runID, status, report.Stats); err != nil {
		return report, fmt.Errorf("finish sync run: %w", err)
	}
	progress(options.Progress, ProgressEvent{Stage: ProgressRunFinished, RunID: runID, Stats: report.Stats})

	if cancelErr != nil {
		return report, fmt.Errorf("sync cancelled; progress saved as partial run: %w", cancelErr)
	}
	if abortErr != nil {
		return report, &PartialSyncError{Err: abortErr}
	}
	if report.ArtistsFailed > 0 {
		return report, &ArtistSyncsFailedError{Count: report.ArtistsFailed}
	}

	return report, nil
}

func (s SyncCatalog) filterFreshArtists(ctx context.Context, artists []catalog.Artist, syncRun SyncRun) ([]catalog.Artist, int, error) {
	if len(artists) == 0 {
		return artists, 0, nil
	}

	now := s.clock.Now()
	pending := make([]catalog.Artist, 0, len(artists))
	skipped := 0
	for _, artist := range artists {
		finishedAt, spotifyIDs, ok, err := s.repository.LastArtistSyncCheckpoint(ctx, artist, syncRun)
		if err != nil {
			return nil, 0, fmt.Errorf("read last artist sync checkpoint %s: %w", artist.Slug, err)
		}
		if ok && spotifyIDs == spotifyIDsFingerprint(artist) && now.Sub(finishedAt) < artistSyncFreshness {
			skipped++
			continue
		}
		pending = append(pending, artist)
	}

	return pending, skipped, nil
}

func (s SyncCatalog) syncArtist(ctx context.Context, runID int64, configuredArtist catalog.Artist, baseEvent ProgressEvent, progressFunc func(ProgressEvent)) (SyncStats, error) {
	stats := SyncStats{}
	seenReleases := map[string]struct{}{}
	spotifyIDs := configuredArtist.AllSpotifyIDs()
	for spotifyIndex, spotifyID := range spotifyIDs {
		event := baseEvent
		event.Stage = ProgressSpotifyStarted
		event.SpotifyID = spotifyID
		event.SpotifyIDIndex = spotifyIndex + 1
		event.SpotifyIDTotal = len(spotifyIDs)
		progress(progressFunc, event)

		spotifyArtist, err := s.fetcher.GetArtist(ctx, spotifyID)
		if err != nil {
			return SyncStats{}, fmt.Errorf("get Spotify artist %s: %w", spotifyID, err)
		}

		// Spotify does not list compilation albums on the artist page, so the
		// compilation group is not requested: only discography (album, single)
		// and appearances are synced.
		releases, err := s.fetcher.GetArtistAlbums(ctx, spotifyID, []string{"album", "single", "appears_on"})
		if err != nil {
			return SyncStats{}, fmt.Errorf("get Spotify artist albums %s: %w", spotifyID, err)
		}
		event.Stage = ProgressReleasesFetched
		event.ReleaseTotal = len(releases)
		progress(progressFunc, event)

		releaseTracks := make([]catalog.ReleaseTracks, 0, len(releases))
		for releaseIndex, release := range releases {
			if release.SpotifyID == "" {
				continue
			}
			if _, ok := seenReleases[release.SpotifyID]; ok {
				continue
			}
			seenReleases[release.SpotifyID] = struct{}{}

			event.Stage = ProgressReleaseStarted
			event.ReleaseID = release.SpotifyID
			event.ReleaseName = release.Name
			event.ReleaseIndex = releaseIndex + 1
			event.ReleaseTotal = len(releases)
			progress(progressFunc, event)

			fullRelease, err := s.fetcher.GetAlbum(ctx, release.SpotifyID)
			if err != nil {
				return SyncStats{}, fmt.Errorf("get Spotify album %s: %w", release.SpotifyID, err)
			}
			tracks, err := s.fetcher.GetAlbumTracks(ctx, release.SpotifyID)
			if err != nil {
				return SyncStats{}, fmt.Errorf("get Spotify album tracks %s: %w", release.SpotifyID, err)
			}
			releaseTracks = append(releaseTracks, catalog.ReleaseTracks{Release: fullRelease, Tracks: deduplicateTracks(tracks)})
		}

		artistStats, err := s.repository.SaveArtistCatalog(ctx, runID, configuredArtist, spotifyArtist, releaseTracks, s.clock.Now())
		if err != nil {
			return SyncStats{}, fmt.Errorf("save artist catalog %s: %w", spotifyID, err)
		}
		stats = stats.Add(artistStats)
		event.Stage = ProgressSpotifySaved
		event.Stats = artistStats
		progress(progressFunc, event)
	}

	return stats, nil
}

func progress(progressFunc func(ProgressEvent), event ProgressEvent) {
	if progressFunc != nil {
		progressFunc(event)
	}
}

type syncAborter interface {
	AbortSync() bool
}

func shouldAbortSync(err error) bool {
	if err == nil {
		return false
	}

	var aborter syncAborter
	if errors.As(err, &aborter) && aborter.AbortSync() {
		return true
	}

	message := strings.ToUpper(err.Error())
	return strings.Contains(message, "QUOTA_EXCEEDED") ||
		strings.Contains(message, "SPOTIFY REQUESTED RETRY AFTER") && strings.Contains(message, "ABOVE MAX WAIT")
}

func enabledArtists(artists []catalog.Artist, slug string, policy catalog.ProfileSyncPolicy) []catalog.Artist {
	enabled := make([]catalog.Artist, 0, len(artists))
	for _, artist := range artists {
		syncable := artist.SyncableSpotifyIDs(policy)
		if !artist.Enabled || len(syncable) == 0 {
			continue
		}
		// Sync only sees reviewed profiles; unlinked or blocked ones never reach Spotify.
		artist.SpotifyID = ""
		artist.SpotifyIDs = syncable
		if slug != "" && artist.Slug != slug {
			continue
		}
		enabled = append(enabled, artist)
	}

	return enabled
}

func filterResumedArtists(artists []catalog.Artist, completed map[string]string) ([]catalog.Artist, int) {
	if len(completed) == 0 {
		return artists, 0
	}

	pending := make([]catalog.Artist, 0, len(artists))
	resumed := 0
	for _, artist := range artists {
		if completed[artist.Slug] == spotifyIDsFingerprint(artist) {
			resumed++
			continue
		}
		pending = append(pending, artist)
	}

	return pending, resumed
}

func SpotifyIDsFingerprint(artist catalog.Artist) string {
	return spotifyIDsFingerprint(artist)
}

func spotifyIDsFingerprint(artist catalog.Artist) string {
	data, err := json.Marshal(artist.AllSpotifyIDs())
	if err != nil {
		return ""
	}

	return string(data)
}

func deduplicateTracks(tracks []catalog.Track) []catalog.Track {
	deduped := make([]catalog.Track, 0, len(tracks))
	seen := map[string]struct{}{}
	for _, track := range tracks {
		if track.SpotifyID == "" {
			continue
		}
		if _, ok := seen[track.SpotifyID]; ok {
			continue
		}
		seen[track.SpotifyID] = struct{}{}
		deduped = append(deduped, track)
	}

	return deduped
}

// MarketOrDefault returns the market a sync run records for market: the
// trimmed value, or the default market when empty.
func MarketOrDefault(market string) string {
	return marketOrDefault(market)
}

func marketOrDefault(market string) string {
	market = strings.TrimSpace(market)
	if market == "" {
		return "ES"
	}

	return market
}
