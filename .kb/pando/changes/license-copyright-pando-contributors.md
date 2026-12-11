---
created_at: 2026-12-10T22:52:38.032354258Z
updated_at: 2026-12-10T22:52:38.032354258Z
tags:
    - change
    - license
---
# LICENSE: fork copyright attributed to "Pando contributors" (2026-12-10)

What: in `LICENSE` (already MIT), the line `Copyright (c) 2025 José F. Rives (Pando fork)` was replaced by `Copyright (c) 2025 Pando contributors`. The original OpenCode author line (Kujtim Hoxha) is kept, as MIT requires the original notice to be retained.

Why: maintainer request: no personal-name copyright in the license file.

Commit: 730e1e9f `chore(license): attribute Pando fork copyright to Pando contributors`, rebased on top of remote main 7d6ca972 (CORE-27 gate screen) and pushed to origin/main.

Not changed: README.md line "Maintained by **José F. Rives**" and `.kb/.pmngr` spec verification metadata still name the maintainer.

Verification: `head -4 LICENSE`; `main` == `main@origin` after push.