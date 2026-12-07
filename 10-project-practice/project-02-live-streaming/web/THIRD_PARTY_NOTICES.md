# Third-party browser libraries

The player loads exact release versions from jsDelivr at runtime. The browser needs access to the CDN when opening `/player/`.

| Library | Version | Upstream | License |
|---|---:|---|---|
| flv.js | 1.6.2 | https://github.com/bilibili/flv.js/releases/tag/v1.6.2 | Apache-2.0 |
| hls.js | 1.7.4 | https://github.com/video-dev/hls.js/releases/tag/v1.7.4 | Apache-2.0 |

The dependency versions are pinned in `index.html`; do not change them without updating this notice and re-running browser E2E. Both upstream projects publish their license text in the tagged source repositories.
