# private/

This directory is the maintainers' private notes. It lives in the private
huddle-go repository only: the public export leaves it out entirely
(`docs/public-export.md`, "Paths to exclude"), and `scrub_test.go` skips it.

What goes here: text that was moved out of the tree before publishing
(IMM-2819) because it describes weaknesses or private layout, kept verbatim
with a note of the file it came from.

Rules:

- Do not link to anything in `private/` from a file outside it. A link would
  dangle in the public repository.
- Do not list it in `llms.txt` (the public `llms.txt` is the export's own).
- Nothing here may be needed to build, test or run the project.

Contents:

- `deploy-risks.md`: the "Known residual risks" section and the cluster-admin
  bullet of `deploy/prod/README.md`, and the risk and guard rationale
  comments of `deploy/prod/deployer-token.yaml`, `deploy/dev/deployer-token.yaml`
  and `deploy/prod/deployer-guard-policy.yaml`, plus the original wording of
  the few lines edited in `deploy/prod/README.md` and `deploy/dev/README.md`.
