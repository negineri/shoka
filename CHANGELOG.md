# Changelog

## [0.3.0](https://github.com/negineri/shoka/compare/v0.2.0...v0.3.0) (2026-12-05)


### Features

* **opds:** serve cover and thumbnail links for series, authors, and tags ([0daf5cf](https://github.com/negineri/shoka/commit/0daf5cf673ddf6e3cb5b1fa1718b8530ad8e9082))
* **opds:** serve cover and thumbnail links for series, authors, and tags ([e29c2dc](https://github.com/negineri/shoka/commit/e29c2dcfff1638dd81f570649d1ca422c89fd283))

## [0.2.0](https://github.com/negineri/shoka/compare/v0.1.2...v0.2.0) (2026-12-05)


### Features

* **opds:** add OPDS PSE 1.2 page streaming support ([3645a6d](https://github.com/negineri/shoka/commit/3645a6d89961d31a13283e6e3c1a3d11a1b7bd87))
* **opds:** OPDS PSE 1.2 によるページ単位の配信に対応 ([e137fa0](https://github.com/negineri/shoka/commit/e137fa095f32a95f92e333ee91ea6eb80aacb9d5))


### Bug Fixes

* **meta:** support JPEG XL and AVIF covers with fallback and warn logging ([ce126f9](https://github.com/negineri/shoka/commit/ce126f92b05b8ce07a1923ad9595eb368d074b2f))
* **meta:** support JPEG XL and AVIF covers with fallback and warn logging ([7f8e1a8](https://github.com/negineri/shoka/commit/7f8e1a884db4432b84b173f014989fe455d9eae6))
* **meta:** use os.CreateTemp in external decoders to satisfy gosec G703 ([149550c](https://github.com/negineri/shoka/commit/149550ce3d3afc35a0d2629743844f0eb382cb60))
* **web:** display source locations in smb:// URL format ([113d5f4](https://github.com/negineri/shoka/commit/113d5f48c9302b35fc71dc961671c4304d122df3))
* **web:** display source locations in smb:// URL format ([e620657](https://github.com/negineri/shoka/commit/e620657f4d85da36679c0147e76e4e33d09b41a0))

## [0.1.2](https://github.com/negineri/shoka/compare/v0.1.1...v0.1.2) (2026-12-05)


### Bug Fixes

* **auth:** restore Path and HttpOnly on session cookie ([cde95fd](https://github.com/negineri/shoka/commit/cde95fd6bb72c72d8d322039902f485b1178d694))
* **auth:** restore Path and HttpOnly on session cookie ([50690b2](https://github.com/negineri/shoka/commit/50690b2c96309e8460a89a7212744a582e8fed5a))

## [0.1.1](https://github.com/negineri/shoka/compare/v0.1.0...v0.1.1) (2026-12-05)


### Bug Fixes

* **smb:** ignore net.ErrClosed from conn.Close after Logoff ([8dc0dc2](https://github.com/negineri/shoka/commit/8dc0dc2ea238b92dc81736f1fa054f4d1c9ad017))
* **smb:** ignore net.ErrClosed from conn.Close after Logoff ([d4def20](https://github.com/negineri/shoka/commit/d4def2020ef9724ece01996b5cdd8f579e1fd206))

## 0.1.0 (2026-12-05)


### Features

* add --version flag with version embedded at build time ([8c90338](https://github.com/negineri/shoka/commit/8c90338c464d8dd7b89b6c68f05e9e889064d0f6))


### Bug Fixes

* **smb:** migrate to cloudsoda/go-smb2 and recover from scan panics ([e6195f1](https://github.com/negineri/shoka/commit/e6195f147f2a1bdad9923265cc8bc8d6832a7e1b))
