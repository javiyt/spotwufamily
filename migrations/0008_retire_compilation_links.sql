-- The sync no longer requests the Spotify `compilation` group, because
-- Spotify does not list compilation albums on the artist page. Retire the
-- existing artist associations to compilation albums so the site mirrors
-- the Spotify artist page (discography plus appearances).

UPDATE artist_albums
SET active = 0, missing_since = '2026-12-02T00:00:00Z'
WHERE active = 1
  AND album_id IN (SELECT spotify_id FROM albums WHERE album_type = 'compilation');

-- Artist track links of tracks that appear only on compilation albums are
-- retired as well, while tracks that also appear on a non-compilation album stay.
UPDATE artist_tracks
SET active = 0, missing_since = '2026-12-02T00:00:00Z'
WHERE active = 1
  AND track_id IN (
    SELECT atr.track_id
    FROM album_tracks atr
    JOIN albums al ON al.spotify_id = atr.album_id
    WHERE al.album_type = 'compilation'
  )
  AND track_id NOT IN (
    SELECT atr.track_id
    FROM album_tracks atr
    JOIN albums al ON al.spotify_id = atr.album_id
    WHERE al.album_type <> 'compilation'
  );
