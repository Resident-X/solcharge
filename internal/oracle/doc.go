// Package oracle is the predecessor's decision engine and its tests, kept as
// the parity oracle for the new core until parity holds
// (DEC-REBUILD-WITH-PREDECESSOR-PARITY). The parity harness
// (internal/parity) feeds the new core the same inputs at every tick and
// compares the commands.
//
// The files are copied from the predecessor (solcharge v1), directory
// internal/engine, at the commit below. The engine files are byte-identical
// to it apart from the package clause; the test files differ only where a
// decision-step call is routed through parityStep. Files this repository adds
// are listed separately. TestProvenance undoes exactly those changes and
// checks every copied file against its hash.
//
// Provenance commit: d565138ff3fdd7940db8121a09735daa57d3e0c4
//
// SHA-256 of each predecessor file at that commit:
//
//	5b22eaf2ce8b15c7d86a02ed9450cc0e94573491fa6dd8a3fbd16f39375cda7f addendum_test.go
//	6b506af7c859633cc75c75612f4975d485bbc473f94585dff0c93cbb34705caa attrib.go
//	edd7e80eb3f39a6436f84725457cd17c9919039b965ba3ea283c5a15d0f683c8 calib_test.go
//	7dc1d59a474048d68db8bb82fb92b84d412bfc957aac8fdb385fc0851db69f28 engine.go
//	b1374a0f3446523bdd1b163bdaa1af1a893b96c133348a96eeca8f4b14748ca8 engine_test.go
//	72db0d2c31f9ca48ae4a9e33f33b37476d9f160471aaad5660681668d4b073e7 helpers_test.go
//	c606e0ba5694f68f0a58e1f80b58833af2e6eac92155c5b61036a4aadee03f42 ledger.go
//	c9f7df6659ed81846291643d1ab41a49241a852cf3731eabecc3875321f48d41 ledger_test.go
//	09c1d929d948c60d95f064d95fca74165e7cf3429b665aed6eb4bfa55bbbfd95 loadpv_test.go
//	f122ac995d474dd9b8a1d544f75136e234eef04abf585ebc60f355deb5d91a1f night_test.go
//	1f46332d1e7768c6e97c8878d65bbcd6ad01696f4409e274f41f7104b187dd8a relay.go
//	1209faba48938731e365f6e04679d570cc902e02f532b3c682c6d1c4a6e0a238 review_test.go
//	3fd6c74e90ffa3ff275965a5e7f78267718d3029357f512ffb4d4963752bc519 sanitize.go
//	47c6a47efbddace88a2be31966652993aa23a47179d08faa25c18faf707d84bb schedule.go
//	b4b71cb80f2ad50e725c6dc7b0a7039629d9ed497cf833badd092af84034084b schedule_test.go
//	42b40eaca33027166b714825475f6c04a53a256f1461b76ecc4916474239ba49 session.go
//	9989c826cbcc4344fb536481b0280eacf082c6e026376035e3bc516b564e8145 session_test.go
//	a2d0a9c04e9c96ded30dc6929aaf3f5c4396b11fc3dfe8c018db6df96c8c06b0 settings.go
//	391dea25e89acc173bcc8c762fe1cbdf2382ac4e7c4eaa7a84f6995e16dad0e5 startdelay_test.go
//	262ced89048182126a225ed99c87e207c5bfe3c5fdd9513298feb31b44d9e29b tiers_test.go
//	85ca588208cdc23cd0056d00149d2f4f2b67a1cf969db287c37fa7aa3ca3d214 types.go
//
// Files this repository adds: doc.go, parity_hook_test.go,
// provenance_test.go, registry_test.go, guard_test.go,
// recorded_days_test.go, attribution_test.go, config_defaults_test.go,
// replay.go, replay_test.go, synthetic_day_test.go.
package oracle
