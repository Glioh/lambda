-- Returns no row when the User has spent nothing or their Usage Window has elapsed.
-- name: GetActiveCreditUsage :one
SELECT
	credits_used,
	(window_started_at + make_interval(days => @window_days::int))::timestamptz AS window_ends_at
FROM credit_usage
WHERE user_id = @user_id
	AND window_started_at + make_interval(days => @window_days::int) > now();
