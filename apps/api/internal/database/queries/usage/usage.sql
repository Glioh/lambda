-- The window is measured in hours: adding days to a timestamptz follows the session time
-- zone's calendar, which would shorten or lengthen a window spanning a DST change.
-- name: GetActiveCreditUsage :one
SELECT
	credits_used,
	(window_started_at + make_interval(hours => sqlc.arg(window_days)::int * 24))::timestamptz AS window_ends_at
FROM credit_usage
WHERE user_id = sqlc.arg(user_id)
	AND window_started_at + make_interval(hours => sqlc.arg(window_days)::int * 24) > now();

-- name: ChargeCredit :one
INSERT INTO credit_usage AS u (user_id, window_started_at, credits_used)
VALUES (sqlc.arg(user_id), now(), 1)
ON CONFLICT (user_id) DO UPDATE SET
	window_started_at = CASE
		WHEN u.window_started_at + make_interval(hours => sqlc.arg(window_days)::int * 24) <= now() THEN now()
		ELSE u.window_started_at
	END,
	credits_used = CASE
		WHEN u.window_started_at + make_interval(hours => sqlc.arg(window_days)::int * 24) <= now() THEN 1
		ELSE u.credits_used + 1
	END
WHERE u.window_started_at + make_interval(hours => sqlc.arg(window_days)::int * 24) <= now()
	OR u.credits_used < sqlc.arg(allowance)::bigint
RETURNING credits_used;
