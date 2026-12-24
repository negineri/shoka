# Changelog

## [0.12.2](https://github.com/negineri/shoka/compare/v0.12.1...v0.12.2) (2026-12-24)


### Bug Fixes

* **library:** release cache flights when the producer panics ([ac254da](https://github.com/negineri/shoka/commit/ac254da9b6a8ad5a024c285140f76ec3d630be7c))

## [0.12.1](https://github.com/negineri/shoka/compare/v0.12.0...v0.12.1) (2026-12-24)


### Bug Fixes

* **opds:** use file mtime for entry updated timestamp ([#50](https://github.com/negineri/shoka/issues/50)) ([117cf97](https://github.com/negineri/shoka/commit/117cf97b1e3fa2f3c8f4e1eb58b8f628c2407031))

## [0.12.0](https://github.com/negineri/shoka/compare/v0.11.0...v0.12.0) (2026-12-22)


### Features

* **opds:** add unread and reading books navigation ([#48](https://github.com/negineri/shoka/issues/48)) ([61f816b](https://github.com/negineri/shoka/commit/61f816b1ef6ce054b45a9a020817e588e90b5b28))

## [0.11.0](https://github.com/negineri/shoka/compare/v0.10.0...v0.11.0) (2026-12-17)


### Features

* **opds:** carry PSE options in path and add URL builder ([#44](https://github.com/negineri/shoka/issues/44)) ([b22db74](https://github.com/negineri/shoka/commit/b22db744590a2415389529c34b1f046ecf261f09))

## [0.10.0](https://github.com/negineri/shoka/compare/v0.9.0...v0.10.0) (2026-12-17)


### Features

* **device:** add device authorization flow ([#43](https://github.com/negineri/shoka/issues/43)) ([15e2236](https://github.com/negineri/shoka/commit/15e2236bbfaf391857a52df5d94cbe8955079815))
* **opds:** add CORS support for browser-based readers ([96c1fff](https://github.com/negineri/shoka/commit/96c1fff83410127d6a55a06c861f28cde00374f7))


### Bug Fixes

* **deps:** update module golang.org/x/image to v0.49.0 ([#36](https://github.com/negineri/shoka/issues/36)) ([2d7a850](https://github.com/negineri/shoka/commit/2d7a8501d095a3c35fd43d5b28321086dee8cff2))

## [0.9.0](https://github.com/negineri/shoka/compare/v0.8.0...v0.9.0) (2026-12-11)


### Features

* **library:** compress multiple pages of a book in parallel during prefetch ([#33](https://github.com/negineri/shoka/issues/33)) ([a742cbf](https://github.com/negineri/shoka/commit/a742cbff45aa2740b837f27425449d152d37a983))


### Bug Fixes

* **meta:** decode 4-component CMYK JPEG without Adobe APP14 marker ([#34](https://github.com/negineri/shoka/issues/34)) ([1a843d2](https://github.com/negineri/shoka/commit/1a843d20ece66815b3fdb2b9568c3e50e408e1d7))

## [0.8.0](https://github.com/negineri/shoka/compare/v0.7.0...v0.8.0) (2026-12-06)


### Features

* **opds:** add pseQuality option to compress page images for mobile ([#31](https://github.com/negineri/shoka/issues/31)) ([eb80106](https://github.com/negineri/shoka/commit/eb80106471703dfdd6ec29058b5bb192ed12ce6f))

## [0.7.0](https://github.com/negineri/shoka/compare/v0.6.0...v0.7.0) (2026-12-06)


### Features

* **web:** add force rescan, live scan status polling, and fix button wrapping ([#29](https://github.com/negineri/shoka/issues/29)) ([90d6068](https://github.com/negineri/shoka/commit/90d6068d36fff06673f7936dfe0e88efae05525d))

## [0.6.0](https://github.com/negineri/shoka/compare/v0.5.0...v0.6.0) (2026-12-06)


### Features

* **opds:** raise EPUB entry size limit and serve error page when exceeded ([a3640bb](https://github.com/negineri/shoka/commit/a3640bb36feb62126f634e49f4779ce605c83d74))
* **opds:** raise EPUB entry size limit and serve error page when exceeded ([2844bba](https://github.com/negineri/shoka/commit/2844bba0ed765595a3588f02d7dc60c773b82ade))
* **opds:** set pse:stream link type from delivered page image format ([088c633](https://github.com/negineri/shoka/commit/088c633fb86692198a5667a01255072d75a8d852))
* **opds:** set pse:stream link type from delivered page image format ([96b5787](https://github.com/negineri/shoka/commit/96b5787fb165a2a4fa5a98c5f8113c450391189d))

## [0.5.0](https://github.com/negineri/shoka/compare/v0.4.0...v0.5.0) (2026-12-06)


### Features

* **opds:** preserve page filename and extension in Content-Disposition ([36ac958](https://github.com/negineri/shoka/commit/36ac958c367f7a95d837df25e951b48b06fc3495))
* **opds:** preserve page filename and extension in Content-Disposition ([b1a3a7e](https://github.com/negineri/shoka/commit/b1a3a7e617423e0395b0417e903be06cf7ed7dca))


### Bug Fixes

* **meta:** avoid integer overflow conversions in PNG chunk parser ([e6aeea0](https://github.com/negineri/shoka/commit/e6aeea08f20eaa8527aadc026e390003fee729ff))
* **meta:** ignore invalid CRCs in PNG ancillary chunks ([febc827](https://github.com/negineri/shoka/commit/febc82739d2c5fa158190eb82f5c82b7b183e1e6))
* **meta:** ignore invalid CRCs in PNG ancillary chunks ([c6a6e94](https://github.com/negineri/shoka/commit/c6a6e944549d37afc0d913c9548e0c4459e7eb87))

## [0.4.0](https://github.com/negineri/shoka/compare/v0.3.0...v0.4.0) (2026-12-06)


### Features

* **search:** match authors ignoring spaces and search contributors, tags, publisher ([adb6c87](https://github.com/negineri/shoka/commit/adb6c87d3d260dac9c804574bdac7344b5c9e92a))
* **search:** 著者名の表記揺れ吸収と、著者以外の作成者・タグ・出版社の検索対応 ([78e9d2a](https://github.com/negineri/shoka/commit/78e9d2a1886a8e853ae763b93a3c497f66ea1490))


### Bug Fixes

* **deps:** update module github.com/go-jose/go-jose/v4 to v4.1.9 ([#18](https://github.com/negineri/shoka/issues/18)) ([a5b5808](https://github.com/negineri/shoka/commit/a5b58080f7511ff308c3bf27646d5a8685ecf12c))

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
