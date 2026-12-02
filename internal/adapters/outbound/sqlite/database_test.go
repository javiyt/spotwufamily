package sqlite_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	sqliteadapter "github.com/javiyt/spotwufamily/internal/adapters/outbound/sqlite"
	"github.com/javiyt/spotwufamily/internal/application/artists"
	"github.com/javiyt/spotwufamily/internal/application/catalogsync"
	"github.com/javiyt/spotwufamily/internal/domain/catalog"
	"github.com/stretchr/testify/require"
)

func TestMigrateVerifyAndSnapshot(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "catalog.db")

	database := openMigratedDatabase(t, ctx, dbPath)
	defer func() { require.NoError(t, database.Close()) }()

	_, err := database.DB().ExecContext(ctx, `
INSERT INTO configured_artists(slug, name, spotify_id, category, enabled, editorial_order)
VALUES ('wu-tang-clan', 'Wu-Tang Clan', '34EP7KEpOjXcM2TCat1ISk', 'core', 1, 1);
INSERT INTO artist_aliases(artist_slug, alias, position)
VALUES ('wu-tang-clan', 'Wu Tang Clan', 1);`)
	require.NoError(t, err)

	migrations, err := sqliteadapter.EmbeddedMigrations()
	require.NoError(t, err)
	report, err := database.Verify(ctx, migrations)
	require.NoError(t, err)
	require.Equal(t, 8, report.Migrations)
	require.Contains(t, report.Checks, "integrity_check")
	require.Contains(t, report.Checks, "foreign_key_check")

	snapshot, err := database.Snapshot(ctx)
	require.NoError(t, err)
	snapshotText := string(snapshot)
	require.Contains(t, snapshotText, `DELETE FROM "configured_artists";`)
	require.NotContains(t, snapshotText, `DELETE FROM "artist_metadata_refreshes";`)
	require.NotContains(t, snapshotText, `INSERT INTO "artist_metadata_refreshes"`)
	require.Contains(t, snapshotText, `'wu-tang-clan'`)
	require.Contains(t, snapshotText, `'Wu Tang Clan'`)
}

func TestSnapshotRestore(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "catalog.db")
	snapshotPath := filepath.Join(dir, "catalog.snapshot.sql")

	database := openMigratedDatabase(t, ctx, dbPath)
	_, err := database.DB().ExecContext(ctx, `
INSERT INTO configured_artists(slug, name, category, enabled, editorial_order)
VALUES ('gravediggaz', 'Gravediggaz', 'affiliate_group', 0, 2);`)
	require.NoError(t, err)
	require.NoError(t, database.WriteSnapshot(ctx, snapshotPath))
	require.NoError(t, database.Close())

	rebuiltPath := filepath.Join(dir, "rebuilt.db")
	rebuilt := openMigratedDatabase(t, ctx, rebuiltPath)
	defer func() { require.NoError(t, rebuilt.Close()) }()

	require.NoError(t, sqliteadapter.RestoreSnapshot(ctx, rebuilt.DB(), snapshotPath))

	var name string
	err = rebuilt.DB().QueryRowContext(ctx, `SELECT name FROM configured_artists WHERE slug = 'gravediggaz'`).Scan(&name)
	require.NoError(t, err)
	require.Equal(t, "Gravediggaz", name)
}

func TestCompressedSnapshotRestore(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "catalog.db")
	snapshotPath := filepath.Join(dir, "catalog.snapshot.sql.gz")

	database := openMigratedDatabase(t, ctx, dbPath)
	_, err := database.DB().ExecContext(ctx, `
INSERT INTO configured_artists(slug, name, category, enabled, editorial_order)
VALUES ('gravediggaz', 'Gravediggaz', 'affiliate_group', 0, 2);`)
	require.NoError(t, err)
	require.NoError(t, database.WriteSnapshot(ctx, snapshotPath))
	require.NoError(t, database.Close())

	raw, err := os.ReadFile(snapshotPath)
	require.NoError(t, err)
	require.NotContains(t, string(raw), "Gravediggaz")
	snapshot, err := sqliteadapter.ReadSnapshot(snapshotPath)
	require.NoError(t, err)
	require.Contains(t, string(snapshot), "Gravediggaz")

	rebuiltPath := filepath.Join(dir, "rebuilt.db")
	rebuilt := openMigratedDatabase(t, ctx, rebuiltPath)
	defer func() { require.NoError(t, rebuilt.Close()) }()

	require.NoError(t, sqliteadapter.RestoreSnapshot(ctx, rebuilt.DB(), snapshotPath))

	var name string
	err = rebuilt.DB().QueryRowContext(ctx, `SELECT name FROM configured_artists WHERE slug = 'gravediggaz'`).Scan(&name)
	require.NoError(t, err)
	require.Equal(t, "Gravediggaz", name)
}

func TestMigrateDeduplicatesImagesByOwnerAndPosition(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "catalog.db")
	database, err := sqliteadapter.Open(dbPath)
	require.NoError(t, err)
	defer func() { require.NoError(t, database.Close()) }()

	migrations, err := sqliteadapter.EmbeddedMigrations()
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(migrations), 5)
	require.NoError(t, sqliteadapter.ApplyMigrations(database.DB(), migrations[:4]))
	_, err = database.DB().ExecContext(ctx, `
INSERT INTO images(owner_type, owner_id, url, height, width, position)
VALUES
  ('album', 'album-1', 'https://image/old.jpg', 640, 640, 0),
  ('album', 'album-1', 'https://image/new.jpg', 640, 640, 0),
  ('album', 'album-1', 'https://image/thumb.jpg', 64, 64, 1);`)
	require.NoError(t, err)

	require.NoError(t, database.Migrate(ctx))

	requireRowCount(t, database, "images", 2)
	var url string
	err = database.DB().QueryRowContext(ctx, `
SELECT url
FROM images
WHERE owner_type = 'album' AND owner_id = 'album-1' AND position = 0`).Scan(&url)
	require.NoError(t, err)
	require.Equal(t, "https://image/new.jpg", url)
}

func TestArtistMetadataRefreshCheckpoint(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "catalog.db")
	database := openMigratedDatabase(t, ctx, dbPath)
	defer func() { require.NoError(t, database.Close()) }()

	_, ok, err := database.LastArtistMetadataRefresh(ctx, "wu-tang-clan")
	require.NoError(t, err)
	require.False(t, ok)

	refreshedAt := time.Date(2026, 7, 29, 12, 0, 0, 0, time.UTC)
	require.NoError(t, database.SaveArtistMetadataRefresh(ctx, "wu-tang-clan", []string{"34EP7KEpOjXcM2TCat1ISk"}, refreshedAt))

	last, ok, err := database.LastArtistMetadataRefresh(ctx, "wu-tang-clan")
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, refreshedAt, last)
}

func TestSyncRunArtistCheckpointSupportsResume(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "catalog.db")
	database := openMigratedDatabase(t, ctx, dbPath)
	defer func() { require.NoError(t, database.Close()) }()

	configuredArtist := catalog.Artist{
		Slug:      "wu-tang-clan",
		Name:      "Wu-Tang Clan",
		SpotifyID: "34EP7KEpOjXcM2TCat1ISk",
		Category:  catalog.CategoryCore,
		Roles:     []catalog.Category{catalog.CategoryCore},
		Enabled:   true,
	}
	require.NoError(t, database.SaveConfiguredArtists(ctx, []catalog.Artist{configuredArtist}))
	run := catalogsync.SyncRun{StartedAt: fixedTime(), Market: "ES", Full: true}
	runID, err := database.BeginSyncRun(ctx, run)
	require.NoError(t, err)
	require.NoError(t, database.SaveArtistSyncCheckpoint(ctx, runID, configuredArtist, "completed", catalogsync.SyncStats{AlbumsUpserted: 2}, fixedTime()))
	require.NoError(t, database.FinishSyncRun(ctx, runID, "partial", catalogsync.SyncStats{}))

	resumable, ok, err := database.FindResumableSyncRun(ctx, run)

	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, runID, resumable.ID)
	require.Equal(t, catalogsync.SpotifyIDsFingerprint(configuredArtist), resumable.CompletedArtistSpotifyIDs["wu-tang-clan"])
}

func TestLastArtistSyncCheckpoint(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "catalog.db")
	database := openMigratedDatabase(t, ctx, dbPath)
	defer func() { require.NoError(t, database.Close()) }()

	configuredArtist := catalog.Artist{
		Slug:      "wu-tang-clan",
		Name:      "Wu-Tang Clan",
		SpotifyID: "34EP7KEpOjXcM2TCat1ISk",
		Category:  catalog.CategoryCore,
		Roles:     []catalog.Category{catalog.CategoryCore},
		Enabled:   true,
	}
	require.NoError(t, database.SaveConfiguredArtists(ctx, []catalog.Artist{configuredArtist}))
	run := catalogsync.SyncRun{StartedAt: fixedTime(), Market: "ES"}
	runID, err := database.BeginSyncRun(ctx, run)
	require.NoError(t, err)
	require.NoError(t, database.SaveArtistSyncCheckpoint(ctx, runID, configuredArtist, "completed", catalogsync.SyncStats{}, fixedTime()))
	require.NoError(t, database.FinishSyncRun(ctx, runID, "success", catalogsync.SyncStats{}))

	finishedAt, spotifyIDs, ok, err := database.LastArtistSyncCheckpoint(ctx, configuredArtist, run)

	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, fixedTime(), finishedAt)
	require.Equal(t, catalogsync.SpotifyIDsFingerprint(configuredArtist), spotifyIDs)
}

func TestSyncRunArtistCheckpointIgnoresOlderPartialAfterSuccess(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "catalog.db")
	database := openMigratedDatabase(t, ctx, dbPath)
	defer func() { require.NoError(t, database.Close()) }()

	run := catalogsync.SyncRun{StartedAt: fixedTime(), Market: "ES"}
	partialRunID, err := database.BeginSyncRun(ctx, run)
	require.NoError(t, err)
	require.NoError(t, database.FinishSyncRun(ctx, partialRunID, "partial", catalogsync.SyncStats{}))
	successRunID, err := database.BeginSyncRun(ctx, run)
	require.NoError(t, err)
	require.NoError(t, database.FinishSyncRun(ctx, successRunID, "success", catalogsync.SyncStats{}))

	_, ok, err := database.FindResumableSyncRun(ctx, run)

	require.NoError(t, err)
	require.False(t, ok)
}

func TestVerifyFailsWhenMigrationMissing(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "catalog.db")

	database := openMigratedDatabase(t, ctx, dbPath)
	defer func() { require.NoError(t, database.Close()) }()

	_, err := database.DB().ExecContext(ctx, `DELETE FROM schema_migrations`)
	require.NoError(t, err)

	migrations, err := sqliteadapter.EmbeddedMigrations()
	require.NoError(t, err)
	_, err = database.Verify(ctx, migrations)
	require.ErrorContains(t, err, "is not applied")
}

func TestWriteSnapshotDoesNotRewriteUnchangedFile(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "catalog.db")
	snapshotPath := filepath.Join(dir, "catalog.snapshot.sql")

	database := openMigratedDatabase(t, ctx, dbPath)
	defer func() { require.NoError(t, database.Close()) }()

	require.NoError(t, database.WriteSnapshot(ctx, snapshotPath))
	first, err := os.ReadFile(snapshotPath)
	require.NoError(t, err)
	require.NoError(t, database.WriteSnapshot(ctx, snapshotPath))
	second, err := os.ReadFile(snapshotPath)
	require.NoError(t, err)
	require.Equal(t, first, second)
	require.True(t, strings.HasPrefix(string(second), "-- Spot Wu Family catalog snapshot"))
}

func TestWriteCompressedSnapshotDoesNotRewriteUnchangedFile(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "catalog.db")
	snapshotPath := filepath.Join(dir, "catalog.snapshot.sql.gz")

	database := openMigratedDatabase(t, ctx, dbPath)
	defer func() { require.NoError(t, database.Close()) }()

	require.NoError(t, database.WriteSnapshot(ctx, snapshotPath))
	first, err := os.ReadFile(snapshotPath)
	require.NoError(t, err)
	require.NoError(t, database.WriteSnapshot(ctx, snapshotPath))
	second, err := os.ReadFile(snapshotPath)
	require.NoError(t, err)
	require.Equal(t, first, second)

	snapshot, err := sqliteadapter.ReadSnapshot(snapshotPath)
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(string(snapshot), "-- Spot Wu Family catalog snapshot"))
}

func TestSaveArtistCatalogPersistsNormalizedCatalog(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "catalog.db")
	database := openMigratedDatabase(t, ctx, dbPath)
	defer func() { require.NoError(t, database.Close()) }()

	configuredArtist := catalog.Artist{
		Slug:           "wu-tang-clan",
		Name:           "Wu-Tang Clan",
		SpotifyID:      "artist-1",
		Category:       catalog.CategoryCore,
		Roles:          []catalog.Category{catalog.CategoryCore},
		Aliases:        []string{"Wu Tang Clan"},
		Enabled:        true,
		EditorialOrder: 1,
	}
	require.NoError(t, database.SaveConfiguredArtists(ctx, []catalog.Artist{configuredArtist}))
	runID, err := database.BeginSyncRun(ctx, catalogsync.SyncRun{StartedAt: fixedTime(), Market: "ES"})
	require.NoError(t, err)

	stats, err := database.SaveArtistCatalog(
		ctx,
		runID,
		configuredArtist,
		catalog.ArtistCandidate{
			SpotifyID:  "artist-1",
			Name:       "Wu-Tang Clan",
			URL:        "https://artist",
			ImageURL:   "https://artist/image.jpg",
			Images:     []catalog.Image{{URL: "https://artist/image.jpg", Height: 640, Width: 640}, {URL: "https://artist/image-small.jpg", Height: 160, Width: 160}},
			Popularity: 90,
			Followers:  100,
		},
		[]catalog.ReleaseTracks{{
			Release: catalog.Release{
				SpotifyID:            "album-1",
				Name:                 "Album One",
				AlbumType:            "album",
				ReleaseDate:          "1993-11-09",
				ReleaseDatePrecision: "day",
				Label:                "Loud",
				TotalTracks:          1,
				URL:                  "https://album",
				Images:               []catalog.Image{{URL: "https://album/image.jpg", Height: 640, Width: 640}},
				Artists:              []catalog.ArtistCandidate{{SpotifyID: "artist-1", Name: "Wu-Tang Clan"}},
				Copyrights:           []catalog.Copyright{{Text: "1993 Loud", Type: "C"}},
			},
			Tracks: []catalog.Track{{
				SpotifyID:   "track-1",
				Name:        "Track One",
				DiscNumber:  1,
				TrackNumber: 1,
				DurationMS:  120000,
				Explicit:    true,
				ISRC:        "USRC10000001",
				URL:         "https://track",
				Artists:     []catalog.ArtistCandidate{{SpotifyID: "artist-1", Name: "Wu-Tang Clan"}},
			}},
		}},
		fixedTime(),
	)
	require.NoError(t, err)
	require.Equal(t, 1, stats.AlbumsUpserted)
	require.Equal(t, 1, stats.TracksUpserted)
	require.Equal(t, 1, stats.ArtistAlbumsUpserted)
	require.Equal(t, 1, stats.ArtistTracksUpserted)

	requireRowCount(t, database, "configured_artists", 1)
	requireRowCount(t, database, "configured_artist_spotify_ids", 1)
	requireRowCount(t, database, "artist_aliases", 1)
	requireRowCount(t, database, "artists", 1)
	requireRowCount(t, database, "albums", 1)
	requireRowCount(t, database, "tracks", 1)
	requireRowCount(t, database, "album_tracks", 1)
	requireRowCount(t, database, "artist_albums", 1)
	requireRowCount(t, database, "artist_tracks", 1)
	requireRowCount(t, database, "track_artists", 1)
	requireRowCount(t, database, "album_artists", 1)
	requireRowCount(t, database, "images", 3)

	migrations, err := sqliteadapter.EmbeddedMigrations()
	require.NoError(t, err)
	_, err = database.Verify(ctx, migrations)
	require.NoError(t, err)

	exported, err := database.LoadExportCatalog(ctx)
	require.NoError(t, err)
	require.Len(t, exported.Artists, 1)
	require.Len(t, exported.Albums, 1)
	require.Len(t, exported.Tracks, 1)
	require.Equal(t, "Wu-Tang Clan", exported.Artists[0].Name)
	require.Equal(t, "Album One", exported.Albums[0].Name)
	require.Equal(t, "wu-tang-clan", exported.Albums[0].Related[0].Slug)
	require.Equal(t, "Track One", exported.Albums[0].Tracks[0].Name)
	require.Equal(t, "Wu-Tang Clan", exported.Tracks[0].Artists[0].Name)
}

func TestLoadExportCatalogBuildsSpotifyURLForConfiguredArtistsWithoutSyncedMetadata(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "catalog.db")
	database := openMigratedDatabase(t, ctx, dbPath)
	defer func() { require.NoError(t, database.Close()) }()

	require.NoError(t, database.SaveConfiguredArtists(ctx, []catalog.Artist{{
		Slug:           "killarmy",
		Name:           "Killarmy",
		SpotifyID:      "5wwleY8YnxnutxOExPVoJb",
		ImageURL:       "https://i.scdn.co/image/killarmy",
		Category:       catalog.CategoryAffiliateGroup,
		Roles:          []catalog.Category{catalog.CategoryAffiliateGroup},
		Aliases:        []string{},
		Enabled:        true,
		EditorialOrder: 1,
	}}))

	exported, err := database.LoadExportCatalog(ctx)

	require.NoError(t, err)
	require.Len(t, exported.Artists, 1)
	require.Equal(t, "https://open.spotify.com/artist/5wwleY8YnxnutxOExPVoJb", exported.Artists[0].SpotifyURL)
	require.Equal(t, "https://i.scdn.co/image/killarmy", exported.Artists[0].ImageURL)
}

func TestSaveArtistCatalogReplacesAlbumImageAtPosition(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "catalog.db")
	database := openMigratedDatabase(t, ctx, dbPath)
	defer func() { require.NoError(t, database.Close()) }()

	configuredArtist := catalog.Artist{
		Slug:      "wu-tang-clan",
		Name:      "Wu-Tang Clan",
		SpotifyID: "artist-1",
		Category:  catalog.CategoryCore,
		Roles:     []catalog.Category{catalog.CategoryCore},
		Enabled:   true,
	}
	require.NoError(t, database.SaveConfiguredArtists(ctx, []catalog.Artist{configuredArtist}))
	runID, err := database.BeginSyncRun(ctx, catalogsync.SyncRun{StartedAt: fixedTime(), Market: "ES"})
	require.NoError(t, err)

	releaseTracks := []catalog.ReleaseTracks{{
		Release: catalog.Release{
			SpotifyID: "album-1",
			Name:      "Album One",
			AlbumType: "album",
			Images:    []catalog.Image{{URL: "https://image/old.jpg", Height: 640, Width: 640}},
		},
	}}
	_, err = database.SaveArtistCatalog(ctx, runID, configuredArtist, catalog.ArtistCandidate{SpotifyID: "artist-1", Name: "Wu-Tang Clan"}, releaseTracks, fixedTime())
	require.NoError(t, err)

	releaseTracks[0].Release.Images[0].URL = "https://image/new.jpg"
	_, err = database.SaveArtistCatalog(ctx, runID, configuredArtist, catalog.ArtistCandidate{SpotifyID: "artist-1", Name: "Wu-Tang Clan"}, releaseTracks, fixedTime())
	require.NoError(t, err)

	requireRowCount(t, database, "images", 1)
	exported, err := database.LoadExportCatalog(ctx)
	require.NoError(t, err)
	require.Len(t, exported.Albums, 1)
	require.Equal(t, "https://image/new.jpg", exported.Albums[0].ImageURL)
}

func TestCachedSpotifyAlbumFetcherReadsSyncedArtistAlbumsAndTracks(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "catalog.db")
	database := openMigratedDatabase(t, ctx, dbPath)
	defer func() { require.NoError(t, database.Close()) }()

	configuredArtist := catalog.Artist{
		Slug:      "wu-tang-clan",
		Name:      "Wu-Tang Clan",
		SpotifyID: "artist-1",
		Category:  catalog.CategoryCore,
		Roles:     []catalog.Category{catalog.CategoryCore},
		Enabled:   true,
	}
	require.NoError(t, database.SaveConfiguredArtists(ctx, []catalog.Artist{configuredArtist}))
	runID, err := database.BeginSyncRun(ctx, catalogsync.SyncRun{StartedAt: fixedTime(), Market: "ES"})
	require.NoError(t, err)
	_, err = database.SaveArtistCatalog(
		ctx,
		runID,
		configuredArtist,
		catalog.ArtistCandidate{SpotifyID: "artist-1", Name: "Wu-Tang Clan"},
		[]catalog.ReleaseTracks{{
			Release: catalog.Release{
				SpotifyID:   "album-1",
				Name:        "Album One",
				AlbumType:   "album",
				ReleaseDate: "1993-11-09",
				Artists:     []catalog.ArtistCandidate{{SpotifyID: "artist-1", Name: "Wu-Tang Clan"}},
			},
			Tracks: []catalog.Track{{
				SpotifyID:   "track-1",
				Name:        "Track One",
				DiscNumber:  1,
				TrackNumber: 1,
				Artists: []catalog.ArtistCandidate{
					{SpotifyID: "artist-1", Name: "Wu-Tang Clan"},
					{SpotifyID: "featured-artist", Name: "Featured Artist"},
				},
			}},
		}},
		fixedTime(),
	)
	require.NoError(t, err)

	albums, err := database.GetCachedArtistAlbums(ctx, "artist-1", []string{"album"})
	require.NoError(t, err)
	require.Len(t, albums, 1)
	require.Equal(t, "album-1", albums[0].SpotifyID)

	album, err := database.GetCachedAlbum(ctx, "album-1")
	require.NoError(t, err)
	require.Equal(t, "Album One", album.Name)

	tracks, err := database.GetCachedAlbumTracks(ctx, "album-1")
	require.NoError(t, err)
	require.Len(t, tracks, 1)
	require.Equal(t, "track-1", tracks[0].SpotifyID)
	require.Equal(t, "featured-artist", tracks[0].Artists[1].SpotifyID)

	_, err = database.GetCachedArtistAlbums(ctx, "missing-artist", []string{"album"})
	require.ErrorIs(t, err, artists.ErrCacheMiss)
	_, err = database.GetCachedAlbum(ctx, "missing-album")
	require.ErrorIs(t, err, artists.ErrCacheMiss)
	_, err = database.GetCachedAlbumTracks(ctx, "missing-album")
	require.True(t, errors.Is(err, artists.ErrCacheMiss))
}

func openMigratedDatabase(t *testing.T, ctx context.Context, path string) *sqliteadapter.Database {
	t.Helper()

	database, err := sqliteadapter.Open(path)
	require.NoError(t, err)
	require.NoError(t, database.Migrate(ctx))

	return database
}

func requireRowCount(t *testing.T, database *sqliteadapter.Database, table string, want int) {
	t.Helper()

	var got int
	err := database.DB().QueryRow("SELECT COUNT(*) FROM " + table).Scan(&got)
	require.NoError(t, err)
	require.Equal(t, want, got)
}

func fixedTime() time.Time {
	return time.Date(2026, 7, 28, 12, 0, 0, 0, time.UTC)
}

func TestRetireCompilationLinksMigration(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "catalog.db")
	database := openMigratedDatabase(t, ctx, dbPath)
	defer func() { require.NoError(t, database.Close()) }()

	migrations, err := sqliteadapter.EmbeddedMigrations()
	require.NoError(t, err)
	var retireSQL string
	for _, migration := range migrations {
		if migration.Version == 8 {
			retireSQL = migration.SQL
		}
	}
	require.NotEmpty(t, retireSQL, "migration 8 must retire compilation links")

	_, err = database.DB().ExecContext(ctx, `
INSERT INTO configured_artists(slug, name, spotify_id, category, enabled, editorial_order)
VALUES ('busta-rhymes', 'Busta Rhymes', '1YfEcTuGvBQ8xSD1f53UnK', 'collaborator', 1, 1);
INSERT INTO albums(spotify_id, name, album_type, release_date)
VALUES
  ('al-comp', 'Girly girl energy', 'compilation', '2026-11-27'),
  ('al-comp2', 'Top Hip-Hop 2022', 'compilation', '2022-12-31'),
  ('al-album', 'Turning My Money Over', 'album', '2026-08-28');
INSERT INTO artist_albums(configured_artist_slug, album_id)
VALUES ('busta-rhymes', 'al-comp'), ('busta-rhymes', 'al-album');
INSERT INTO tracks(spotify_id, name)
VALUES
  ('tr-only-comp', 'Track On Compilation'),
  ('tr-shared', 'Shared Track'),
  ('tr-album', 'Album Track');
INSERT INTO album_tracks(album_id, track_id, disc_number, track_number)
VALUES
  ('al-comp', 'tr-only-comp', 1, 1),
  ('al-comp2', 'tr-shared', 1, 1),
  ('al-album', 'tr-shared', 1, 1),
  ('al-album', 'tr-album', 1, 2);
INSERT INTO artist_tracks(configured_artist_slug, track_id)
VALUES ('busta-rhymes', 'tr-only-comp'), ('busta-rhymes', 'tr-shared'), ('busta-rhymes', 'tr-album');`)
	require.NoError(t, err)

	for _, statement := range strings.Split(retireSQL, ";") {
		if strings.TrimSpace(statement) == "" {
			continue
		}
		_, err = database.DB().ExecContext(ctx, statement)
		require.NoError(t, err)
	}

	requireAssociationActive(t, database, "artist_albums", "album_id", "busta-rhymes", "al-comp", 0)
	requireAssociationActive(t, database, "artist_albums", "album_id", "busta-rhymes", "al-album", 1)
	requireAssociationActive(t, database, "artist_tracks", "track_id", "busta-rhymes", "tr-only-comp", 0)
	requireAssociationActive(t, database, "artist_tracks", "track_id", "busta-rhymes", "tr-shared", 1)
	requireAssociationActive(t, database, "artist_tracks", "track_id", "busta-rhymes", "tr-album", 1)
}

func TestExportCatalogExcludesCompilationAlbumsFromArtistAssociation(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "catalog.db")
	database := openMigratedDatabase(t, ctx, dbPath)
	defer func() { require.NoError(t, database.Close()) }()

	_, err := database.DB().ExecContext(ctx, `
INSERT INTO configured_artists(slug, name, spotify_id, category, enabled, editorial_order)
VALUES ('busta-rhymes', 'Busta Rhymes', '1YfEcTuGvBQ8xSD1f53UnK', 'collaborator', 1, 1);
INSERT INTO configured_artist_spotify_ids(artist_slug, spotify_id, position, primary_id)
VALUES ('busta-rhymes', '1YfEcTuGvBQ8xSD1f53UnK', 0, 1);
INSERT INTO artists(spotify_id, name)
VALUES ('1YfEcTuGvBQ8xSD1f53UnK', 'Busta Rhymes');
INSERT INTO albums(spotify_id, name, album_type, release_date)
VALUES
  ('al-comp', 'Girly girl energy', 'compilation', '2026-11-27'),
  ('al-album', 'Turning My Money Over', 'album', '2026-08-28');
INSERT INTO artist_albums(configured_artist_slug, album_id)
VALUES ('busta-rhymes', 'al-comp'), ('busta-rhymes', 'al-album');
INSERT INTO album_artists(album_id, artist_id, position)
VALUES ('al-comp', '1YfEcTuGvBQ8xSD1f53UnK', 0);`)
	require.NoError(t, err)

	exported, err := database.LoadExportCatalog(ctx)
	require.NoError(t, err)

	require.Len(t, exported.Artists, 1)
	require.Equal(t, 1, exported.Artists[0].ReleaseCount, "the compilation album does not count as a release")

	related := map[string][]string{}
	for _, album := range exported.Albums {
		slugs := make([]string, 0, len(album.Related))
		for _, group := range album.Related {
			slugs = append(slugs, group.Slug)
		}
		related[album.SpotifyID] = slugs
	}
	require.Empty(t, related["al-comp"], "the compilation album has no related configured artists")
	require.Equal(t, []string{"busta-rhymes"}, related["al-album"])
}

func requireAssociationActive(t *testing.T, database *sqliteadapter.Database, table, column, slug, entityID string, wantActive int) {
	t.Helper()

	var active int
	err := database.DB().QueryRow(
		"SELECT active FROM " + table + " WHERE configured_artist_slug = ? AND " + column + " = ?",
		slug, entityID,
	).Scan(&active)
	require.NoError(t, err)
	require.Equal(t, wantActive, active)
}
