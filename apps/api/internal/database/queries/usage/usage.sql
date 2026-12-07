-- Returns no row when the User has spent nothing or their Usage Window has elapsed.
-- The window is measured in hours: adding days to a timestamptz follows the session time
-- zone's calendar, which would shorten or lengthen a window spanning a DST change.
-- name: GetActiveCreditUsage :one
SELECT
	credits_used,
	(window_started_at + make_interval(hours => sqlc.arg(window_days)::int * 24))::timestamptz AS window_ends_at
FROM credit_usage
WHERE user_id = sqlc.arg(user_id)
	AND window_started_at + make_interval(hours => sqlc.arg(window_days)::int * 24) > now();
