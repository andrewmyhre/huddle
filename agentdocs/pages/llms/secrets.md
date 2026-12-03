# Secrets

- Project secrets are delivered to you as environment variables, by name. The names are listed in Project settings, Secrets tab; the values are write-only there. No role can read a value back.
- Use them by name (`$NAME`). Never print them, echo them into the chat, write them to files under `/workspace` (people and project tokens can read that folder), or put them in a URL. Huddle redacts known secret values from output, but do not rely on it.
- The `HUDDLE_` prefix is reserved. The model provider credential is in your environment too but is not one of your secrets: do not print it or send it anywhere.
- You cannot add or change a secret. A person with the Secrets Manager role (a Project Manager and above) sets it in Project settings, Secrets tab. It applies from the next session start.
