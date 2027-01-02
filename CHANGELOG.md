# Changelog

## [0.6.0](https://github.com/tuna-os/remora/compare/v0.5.0...v0.6.0) (2027-01-02)


### Features

* lock_base, remove, base labels and `remora reset` ([#341](https://github.com/tuna-os/remora/issues/341)) ([6744bc5](https://github.com/tuna-os/remora/commit/6744bc514263753bd8b7bccac7e4a9491db092ea))
* **resolve:** lockfile by trial install where dnf has no manifest plugin ([#342](https://github.com/tuna-os/remora/issues/342)) ([a45aecc](https://github.com/tuna-os/remora/commit/a45aeccfacb6ba8f3e54ecf08a205ee828f4b92c))
* **shim:** add an optional bootc wrapper for `bootc customize` ([#336](https://github.com/tuna-os/remora/issues/336)) ([e63594e](https://github.com/tuna-os/remora/commit/e63594e905bb16fdb80abe366b297f4e346d66cc))


### Bug Fixes

* **pacman:** upgrade the base when installing, and hold the kernel ([#338](https://github.com/tuna-os/remora/issues/338)) ([1260869](https://github.com/tuna-os/remora/commit/126086974a15fedb7fb6fa8ea090c3b2edc2c858))

## [0.5.0](https://github.com/tuna-os/remora/compare/v0.4.8...v0.5.0) (2027-01-01)


### Features

* add apt lockfile resolver and CI build verification ([#267](https://github.com/tuna-os/remora/issues/267)) ([c0aed79](https://github.com/tuna-os/remora/commit/c0aed79874fce8ad241a397a6517f4cc7c07bcfa))
* add nix section to bake Nix packages into the derived image ([#225](https://github.com/tuna-os/remora/issues/225)) ([49d5bd6](https://github.com/tuna-os/remora/commit/49d5bd6570c27a9dac268bc1330da835d9bac336))
* name failing phases in errors and add --verbose slog diagnostics ([#252](https://github.com/tuna-os/remora/issues/252)) ([13cd58b](https://github.com/tuna-os/remora/commit/13cd58bb430f7c288e354d552b3dd02b25b31cf1))
* **nix:** add --nix form to remora install and remove ([#248](https://github.com/tuna-os/remora/issues/248)) ([87ef2c6](https://github.com/tuna-os/remora/commit/87ef2c69fe26f671fe1d49cead35cf72800875a4))
* **nix:** add nix.inputs flake inputs with &lt;input&gt;#attr packages and up… ([#258](https://github.com/tuna-os/remora/issues/258)) ([4ad75d1](https://github.com/tuna-os/remora/commit/4ad75d1d645b3ecf3dcdbdc6fb4d92b158c80b63)), refs [#222](https://github.com/tuna-os/remora/issues/222)
* **nix:** re-pin nixpkgs on `remora upgrade` with nix.branch ([#247](https://github.com/tuna-os/remora/issues/247)) ([d9a99fa](https://github.com/tuna-os/remora/commit/d9a99fa7e2f1092e45ad39d528a5d91623f4e4b9)), refs [#222](https://github.com/tuna-os/remora/issues/222)
* persist rejected-digest rollback hold across rebuilds ([#273](https://github.com/tuna-os/remora/issues/273)) ([f2334f8](https://github.com/tuna-os/remora/commit/f2334f84655f7867bd6db9a8dd08237841c52524))


### Bug Fixes

* **apply:** don't stage a rebuild that only rewrites the image manifest ([#298](https://github.com/tuna-os/remora/issues/298)) ([536bfe2](https://github.com/tuna-os/remora/commit/536bfe237dd07994f06962ece30133fe9c7e601e))
* **buildplan:** report a rollback hold that could not be restored ([#296](https://github.com/tuna-os/remora/issues/296)) ([223295b](https://github.com/tuna-os/remora/commit/223295bbb38b71ab7dfef5ad1ed85dee129a71f2))
* **ci:** compare image ID, not manifest digest, on no-op rebuild ([#307](https://github.com/tuna-os/remora/issues/307)) ([81a94da](https://github.com/tuna-os/remora/commit/81a94da6f2b29035d5d48a3f39bcc4bc1b4a43bf)), refs [#302](https://github.com/tuna-os/remora/issues/302)
* **cli:** include Nix packages in list and status output ([#320](https://github.com/tuna-os/remora/issues/320)) ([c7516be](https://github.com/tuna-os/remora/commit/c7516bef8dc54c5388f3a4e28dee2bd367bc820a)), refs [#319](https://github.com/tuna-os/remora/issues/319)
* **cli:** resolve --dir to an absolute, clean path ([#329](https://github.com/tuna-os/remora/issues/329)) ([82732a8](https://github.com/tuna-os/remora/commit/82732a809ff10fccc8ad52f29bf186c0f2a2d6fd)), refs [#324](https://github.com/tuna-os/remora/issues/324) [#324](https://github.com/tuna-os/remora/issues/324)
* **cli:** scope --apply/--soft-reboot help text to apply ([#277](https://github.com/tuna-os/remora/issues/277)) ([438eb72](https://github.com/tuna-os/remora/commit/438eb72942c864e690c830f8ef0a62737b878289))
* **cli:** scope help and command flags to the selected subcommand ([#316](https://github.com/tuna-os/remora/issues/316)) ([027acbe](https://github.com/tuna-os/remora/commit/027acbeb103dd29f4ee3e9f452d80ab47068beb5))
* **e2e:** accept the digest-pinned image reference in the deployment checks ([223295b](https://github.com/tuna-os/remora/commit/223295bbb38b71ab7dfef5ad1ed85dee129a71f2))
* **e2e:** install remora at /usr/local/bin so it survives the rebase ([93cde77](https://github.com/tuna-os/remora/commit/93cde77a4269445ee0d025f82c0e26314520765e))
* **e2e:** mask boot.automount so staged finalization can remount /boot ([223295b](https://github.com/tuna-os/remora/commit/223295bbb38b71ab7dfef5ad1ed85dee129a71f2))
* **e2e:** report the image build's own error when a VM check fails ([536bfe2](https://github.com/tuna-os/remora/commit/536bfe237dd07994f06962ece30133fe9c7e601e))
* **manifest:** reject control characters in base, schedule, image and pa… ([#311](https://github.com/tuna-os/remora/issues/311)) ([788c2f6](https://github.com/tuna-os/remora/commit/788c2f6cce168b73d10c9c2c11025638b0dfe882)), refs [#310](https://github.com/tuna-os/remora/issues/310)
* pin GoReleaser to an exact release and verify its signature ([#255](https://github.com/tuna-os/remora/issues/255)) ([7b95eb4](https://github.com/tuna-os/remora/commit/7b95eb48c09bbd4d11350a6cc7d7e265ad034fc2))
* reject option arguments in remora install ([#271](https://github.com/tuna-os/remora/issues/271)) ([6605c59](https://github.com/tuna-os/remora/commit/6605c5996d31a16b54c35a2278a7c01d0b553e53)), refs [#184](https://github.com/tuna-os/remora/issues/184)
* reject option-like manifest packages ([#283](https://github.com/tuna-os/remora/issues/283)) ([33574ce](https://github.com/tuna-os/remora/commit/33574ceb132058b7f6d31f8986474171f8bf76e1))
* **security:** attest release binaries and checksums.txt ([#264](https://github.com/tuna-os/remora/issues/264)) ([bfafb36](https://github.com/tuna-os/remora/commit/bfafb36e0eaa366e19dda2e5a2a4079cb994dd6a))
* **security:** leave the units of another state directory alone ([#272](https://github.com/tuna-os/remora/issues/272)) ([374666a](https://github.com/tuna-os/remora/commit/374666a80a280b95cc39b56e17e2e4fc9eb064fe)), refs [#193](https://github.com/tuna-os/remora/issues/193)
* **shim:** catch other spellings of upgrade and remove ([#328](https://github.com/tuna-os/remora/issues/328)) ([90722eb](https://github.com/tuna-os/remora/commit/90722ebd3e37585b23a85af0e56c68fbaa6d458f)), refs [#325](https://github.com/tuna-os/remora/issues/325)
* **shim:** intercept leading options and drop dash-words from suggested remora command ([#312](https://github.com/tuna-os/remora/issues/312)) ([f27f10b](https://github.com/tuna-os/remora/commit/f27f10b43d3d15732cb94019b4cc2dd62e558ea4))
* **shim:** pass only package names from pacman and emerge shims to remora ([#322](https://github.com/tuna-os/remora/issues/322)) ([48210bd](https://github.com/tuna-os/remora/commit/48210bd2828293ddf9b1d386f8d23cc96f11121f))
* **shim:** show usage instead of suggesting remora install/remove with n… ([#327](https://github.com/tuna-os/remora/issues/327)) ([2fa5714](https://github.com/tuna-os/remora/commit/2fa57147681915a56ff82c4893d6a1c81e815692)), refs [#326](https://github.com/tuna-os/remora/issues/326)
* **upgrade:** keep a digest-pinned base instead of reporting a new one ([#321](https://github.com/tuna-os/remora/issues/321)) ([c40469c](https://github.com/tuna-os/remora/commit/c40469ceeec4803f07b132e1ca5f3ce19fad58e1)), refs [#318](https://github.com/tuna-os/remora/issues/318)
* verify executable path ownership before writing systemd units ([#270](https://github.com/tuna-os/remora/issues/270)) ([bc9fe30](https://github.com/tuna-os/remora/commit/bc9fe30c5964666886b1a250e64b3f428e31155a))


### Documentation

* add Hive coexistence guidance for non-Hive agents ([#226](https://github.com/tuna-os/remora/issues/226)) ([29293b1](https://github.com/tuna-os/remora/commit/29293b1404e2cf3676c544aa794dfd91a8bc3b0d))
* add proposal 0002 for Nix packages (store placement, Icefish, flak… ([#256](https://github.com/tuna-os/remora/issues/256)) ([71d995d](https://github.com/tuna-os/remora/commit/71d995d980bc22e276495c5f4bb70c68aa6171a3)), refs [#222](https://github.com/tuna-os/remora/issues/222)
* add troubleshooting guide for build failures ([#269](https://github.com/tuna-os/remora/issues/269)) ([2cdea22](https://github.com/tuna-os/remora/commit/2cdea22bea540d956ece3356f7cfddc17a8a94fc))
* **agents:** coverage is uploaded but rejected, not missing ([#214](https://github.com/tuna-os/remora/issues/214)) ([e81eadc](https://github.com/tuna-os/remora/commit/e81eadc873b2132012b505dbb5b8c8a5abc5c7f1))
* align e2e README with run.sh ([#288](https://github.com/tuna-os/remora/issues/288)) ([6139c17](https://github.com/tuna-os/remora/commit/6139c171db4610e784fc0a9e67eafe4938227ac3)), refs [#287](https://github.com/tuna-os/remora/issues/287)
* document high-level architecture for contributors ([#261](https://github.com/tuna-os/remora/issues/261)) ([68d4dd2](https://github.com/tuna-os/remora/commit/68d4dd29ca5e9eff971204b675f29a8739256a70))
* document remora.lock.yaml schema and resolution behavior ([#275](https://github.com/tuna-os/remora/issues/275)) ([fc58540](https://github.com/tuna-os/remora/commit/fc585406fecda3e36a5fb40dc3ad3011ccf2d43e))
* list apt as a lockfile resolver and describe the LocalDigests chec… ([#305](https://github.com/tuna-os/remora/issues/305)) ([549bf8c](https://github.com/tuna-os/remora/commit/549bf8cdfbf577092a3d0fd0bbee10eca84c564b)), refs [#304](https://github.com/tuna-os/remora/issues/304)
* lock Phase 1 scope to experimental sysext backend ([#276](https://github.com/tuna-os/remora/issues/276)) ([05ec542](https://github.com/tuna-os/remora/commit/05ec542aa2b634d8ac5e32242ac3c62757f199d5))
* **migration:** say that init arms the uupd hook before the manifest is written ([#221](https://github.com/tuna-os/remora/issues/221)) ([6842ebf](https://github.com/tuna-os/remora/commit/6842ebf6482d5592ba7a693d00cb642755e1a531))
* **nix:** mark proposal 0002 as shipped ([#260](https://github.com/tuna-os/remora/issues/260)) ([11f06e2](https://github.com/tuna-os/remora/commit/11f06e2f8ec91f950ab5b7a4d3cdf6637ef67f3b)), refs [#222](https://github.com/tuna-os/remora/issues/222)
* **proposals:** point Proposal 0001 target link to tuna-os/tromso ([#259](https://github.com/tuna-os/remora/issues/259)) ([096195a](https://github.com/tuna-os/remora/commit/096195a45bb6364f2aa68456ef2546d5f8d1fd64))
* **roadmap:** name v0.4.8 as the latest release ([#215](https://github.com/tuna-os/remora/issues/215)) ([222199c](https://github.com/tuna-os/remora/commit/222199c32d7c286c20b583282dece9ee28de1f93))
* **roadmap:** record Q4 adoption tracking decision ([#265](https://github.com/tuna-os/remora/issues/265)) ([709cd23](https://github.com/tuna-os/remora/commit/709cd236759921b2e5f53cd0c62831746f9b5a2d))
* **roadmap:** relabel quarters now that 2026 Q4 is current ([#218](https://github.com/tuna-os/remora/issues/218)) ([d53afbe](https://github.com/tuna-os/remora/commit/d53afbe82091a832c91ac9915d175e9d68316e44))
* **runbooks:** add adoption snapshot runbook and record first snapshot ([#266](https://github.com/tuna-os/remora/issues/266)) ([f0200ff](https://github.com/tuna-os/remora/commit/f0200ff3e9263986bc733f2851f6b0f85a40cef8)), refs [#110](https://github.com/tuna-os/remora/issues/110)
* **shim:** say scan() drops dash-words after "--" ([#332](https://github.com/tuna-os/remora/issues/332)) ([8a3d110](https://github.com/tuna-os/remora/commit/8a3d1105dc644521b89404ca034281992e834bcf)), refs [#330](https://github.com/tuna-os/remora/issues/330) [#330](https://github.com/tuna-os/remora/issues/330)
* troubleshoot staged updates lost at shutdown by boot.automount ([#300](https://github.com/tuna-os/remora/issues/300)) ([6061885](https://github.com/tuna-os/remora/commit/6061885ee6a35af2c47ed3ec1c8aea16cbf00119)), refs [#299](https://github.com/tuna-os/remora/issues/299)

## [0.4.8](https://github.com/tuna-os/remora/compare/v0.4.7...v0.4.8) (2026-12-01)


### Bug Fixes

* **ci:** skip pull_request CI run on release-please branches ([#199](https://github.com/tuna-os/remora/issues/199)) ([1e39c08](https://github.com/tuna-os/remora/commit/1e39c08974081b2719e511d596909310a89f6266))
* evaluate the configured coverage threshold ([#203](https://github.com/tuna-os/remora/issues/203)) ([daeadfa](https://github.com/tuna-os/remora/commit/daeadfa05e6fcde169fb8c861c9547e9078a683d))


### Refactoring

* **buildplan:** move the apply no-op and base pin transitions out of the CLI ([#195](https://github.com/tuna-os/remora/issues/195)) ([869b8ed](https://github.com/tuna-os/remora/commit/869b8ed1d045531d000ac5b8b770865e6038628b))
* **factory:** move the rebuild-trigger lifecycle out of the CLI ([#210](https://github.com/tuna-os/remora/issues/210)) ([991ebc5](https://github.com/tuna-os/remora/commit/991ebc53c5159d0dee6b6c2faf440afd72fe6b42)), closes [#209](https://github.com/tuna-os/remora/issues/209)
* **pkgmgr:** give the package-manager family list one owner ([#198](https://github.com/tuna-os/remora/issues/198)) ([b68932b](https://github.com/tuna-os/remora/commit/b68932bef08d29959499a88e7d8c8643a4f659fa))
* **registry:** move digest pinning out of internal/host ([#196](https://github.com/tuna-os/remora/issues/196)) ([fbc9dc0](https://github.com/tuna-os/remora/commit/fbc9dc03eb6a3de36e493e57f1226ad9ed678409))


### Documentation

* add migration guide for rpm-ostree users ([#200](https://github.com/tuna-os/remora/issues/200)) ([dc36ac1](https://github.com/tuna-os/remora/commit/dc36ac112f48f3c893cb0e60c83a4f3624c3ebd2))
* **readme:** link the rpm-ostree migration guide ([#201](https://github.com/tuna-os/remora/issues/201)) ([27268f2](https://github.com/tuna-os/remora/commit/27268f2a4fb5587605233781d49ce3450a98f18a))

## [0.4.7](https://github.com/tuna-os/remora/compare/v0.4.6...v0.4.7) (2026-11-13)


### Documentation

* record golangci-lint as an enforced CI check ([#182](https://github.com/tuna-os/remora/issues/182)) ([681f478](https://github.com/tuna-os/remora/commit/681f478d71400870597351117c945f33d859b0fe))

## [0.4.6](https://github.com/tuna-os/remora/compare/v0.4.5...v0.4.6) (2026-10-17)


### Bug Fixes

* reconcile runtime units with manifest ([#172](https://github.com/tuna-os/remora/issues/172)) ([75363dd](https://github.com/tuna-os/remora/commit/75363dda2b3d1b6a62f47437132d3ec20a23e44b))


### Documentation

* guide donors to online round-robin Hive setup (#contribute) ([af33b4f](https://github.com/tuna-os/remora/commit/af33b4fe0db792ed1bb3421d1f92170e17c2b2f6))

## [0.4.5](https://github.com/tuna-os/remora/compare/v0.4.4...v0.4.5) (2026-10-16)


### Documentation

* add realistic configuration examples to README ([#170](https://github.com/tuna-os/remora/issues/170)) ([f3f5d36](https://github.com/tuna-os/remora/commit/f3f5d36e41cfa8aedb5fc12b00460f918f0eddaa))

## [0.4.4](https://github.com/tuna-os/remora/compare/v0.4.3...v0.4.4) (2026-10-15)


### Bug Fixes

* **dnf:** copy up rpmdb before install to avoid overlayfs corruption ([#98](https://github.com/tuna-os/remora/issues/98)) ([3e6d4c2](https://github.com/tuna-os/remora/commit/3e6d4c2a63bae7ae83fcf0a1eb58e6979749c009))

## [0.4.3](https://github.com/tuna-os/remora/compare/v0.4.2...v0.4.3) (2026-09-23)


### Documentation

* propose remora support for bases without a package manager ([#82](https://github.com/tuna-os/remora/issues/82)) ([cae1143](https://github.com/tuna-os/remora/commit/cae1143f05e47379388cc961b2c916800c931029))
* scope --apply and --soft-reboot to the apply command ([#65](https://github.com/tuna-os/remora/issues/65)) ([a9a1bbe](https://github.com/tuna-os/remora/commit/a9a1bbe435bd25ea1a5ae54f6e3c0197a8e054c8))

## [0.4.2](https://github.com/tuna-os/remora/compare/v0.4.1...v0.4.2) (2026-09-03)


### Documentation

* add a rollback runbook for a bad remora build ([#62](https://github.com/tuna-os/remora/issues/62)) ([52684a6](https://github.com/tuna-os/remora/commit/52684a64c796819ece832f55a72f193a8b6bb99c))

## [0.4.1](https://github.com/tuna-os/remora/compare/v0.4.0...v0.4.1) (2026-09-02)


### Documentation

* **roadmap:** plan the post-v0.4.0 period ([#58](https://github.com/tuna-os/remora/issues/58)) ([48bc05f](https://github.com/tuna-os/remora/commit/48bc05fd94dc7bdfeb72b05dbcfefe7d6b8e15f7))

## [0.4.0](https://github.com/tuna-os/remora/compare/v0.3.0...v0.4.0) (2026-08-26)


### Features

* resolve packages to a lockfile so unchanged rebuilds are free ([#34](https://github.com/tuna-os/remora/issues/34)) ([4634ee0](https://github.com/tuna-os/remora/commit/4634ee0f8610c3517ccf3ea1e5293143339d4a3b))


### Documentation

* **roadmap:** correct why the TunaOS image pin matters ([#32](https://github.com/tuna-os/remora/issues/32)) ([c671951](https://github.com/tuna-os/remora/commit/c67195198c123bae7593378079765877b3d00c5d))

## [0.3.0](https://github.com/tuna-os/remora/compare/v0.2.0...v0.3.0) (2026-08-26)


### Features

* **ci:** move CI to Blacksmith runner ([e62d069](https://github.com/tuna-os/remora/commit/e62d06964eb750b891f189a066effb9f9e059f7d))
* digest-pinned bases, reproducible layers, and no-op rebuilds ([#27](https://github.com/tuna-os/remora/issues/27)) ([404ebaf](https://github.com/tuna-os/remora/commit/404ebaf291b4bbb95f66eb1b36f4bcb20be07cc6))
