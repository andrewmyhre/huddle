-- name: GetUserSettings :one
-- A user's stored settings. No row means every setting is its default.
SELECT user_id, show_messages, show_thoughts, show_tool_uses, show_hooks, updated_at, theme, palette, show_timestamps, launch_on_subscription
FROM user_settings
WHERE user_id = sqlc.arg(user_id);

-- name: PatchUserSettings :one
-- Writes the settings a PATCH sent and keeps the rest: a NULL argument
-- means "not sent", so it keeps the stored value, or the column default
-- for a user with no row yet. Every call sets updated_at.
INSERT INTO user_settings (user_id, show_messages, show_thoughts, show_tool_uses, show_hooks, show_timestamps, launch_on_subscription, theme, palette)
VALUES (
    sqlc.arg(user_id),
    COALESCE(sqlc.narg(show_messages)::boolean, true),
    COALESCE(sqlc.narg(show_thoughts)::boolean, true),
    COALESCE(sqlc.narg(show_tool_uses)::boolean, true),
    COALESCE(sqlc.narg(show_hooks)::boolean, false),
    COALESCE(sqlc.narg(show_timestamps)::boolean, false),
    COALESCE(sqlc.narg(launch_on_subscription)::boolean, false),
    COALESCE(sqlc.narg(theme)::text, 'system'),
    COALESCE(sqlc.narg(palette)::text, 'soft')
)
ON CONFLICT (user_id) DO UPDATE SET
    show_messages  = COALESCE(sqlc.narg(show_messages)::boolean, user_settings.show_messages),
    show_thoughts  = COALESCE(sqlc.narg(show_thoughts)::boolean, user_settings.show_thoughts),
    show_tool_uses = COALESCE(sqlc.narg(show_tool_uses)::boolean, user_settings.show_tool_uses),
    show_hooks     = COALESCE(sqlc.narg(show_hooks)::boolean, user_settings.show_hooks),
    show_timestamps = COALESCE(sqlc.narg(show_timestamps)::boolean, user_settings.show_timestamps),
    launch_on_subscription = COALESCE(sqlc.narg(launch_on_subscription)::boolean, user_settings.launch_on_subscription),
    theme          = COALESCE(sqlc.narg(theme)::text, user_settings.theme),
    palette        = COALESCE(sqlc.narg(palette)::text, user_settings.palette),
    updated_at     = now()
RETURNING user_id, show_messages, show_thoughts, show_tool_uses, show_hooks, updated_at, theme, palette, show_timestamps, launch_on_subscription;
