# WebUI retries the extension panel manifest

Date: 2027-01-01. Branch `alchemai-team/extension-panels-retry`, pending owner review.

One failed `GET /api/v1/extensions/ui` left the session without extension panels until a reload, because the
store recorded the failure as an empty, loaded list. It happened when the page opened while the host restarted
or before it had a token.

- `extensionPanelsStore.ts`: a failure keeps `loaded` false and retries after 1 s, doubling up to 30 s.
  Calls made together share one request; `load()` after a failure tries at once.
- `App.tsx`: asks again when the splash reports ready and when the start-up gate opens.

Tests: `extensionPanelsStore.test.ts`, the whole WebUI suite and `tsc`. Not checked in a browser.
