# Product

<!-- impeccable:product-schema 1 -->

## Platform

web

## Users

Platform and operations engineers (SREs, infrastructure engineers) who automate fleets of hosts over SSH, often coming from Ansible, and want automation they can reason about before they run it.

## Product Purpose

sidera is an agentless automation engine: programs, called courses, are written in Starlark and applied to a fleet of hosts over SSH from one controller. Success is a run that does what the course says, ends, and leaves an entry in the logbook that can be replayed and compared.

## Positioning

A course you can trust: courses always end (no unbounded loops, no recursion, step budgets and deadlines), see no clock, randomness or environment except through `ctx`, and take the same path given the same fleet, parameters and operation results. You know the route before you set out.

## Operating Context

Engineers write courses in a project directory (`fleet.star`, `main.star`, `sidera.yaml`, `sidera.lock`), check them with `sidera course preflight`, apply them with `sidera course apply`, and read past runs with `sidera logbook`. Targets need only `sshd` and a POSIX `sh`. Plugins (Go, gRPC) add operations, such as the LXD plugin.

## Capabilities and Constraints

- Terminology (spec §13, Names): course, apply, preflight, simulate, fleet, logbook. One execution is a run.
- Agentless: nothing is installed or left on targets. The engine owns SSH; plugins never hold credentials.
- Explicit data flow: no global mutable state, no fact cache, no variable precedence.
- Static Go binaries for Linux, macOS and Windows; signed releases.
- Pre-1.0: version 0.1.0 as of 2026-12-22.

## Brand Commitments

- Name: sidera (lower case in prose and commands). Wordmark and tagline in Noto Sans (Bold and Regular, SIL Open Font License), as in `assets/logo/sidera-social.png`.
- Metaphor: a star journey. Courses, the fleet and the logbook are binding vocabulary.
- The mark must work as the GitHub avatar and in the README, as a favicon and small icons (16 to 32 px), and in the terminal and docs (monochrome or one colour, PDF guides).
- The mark (chosen 2026-12-27; it replaces the yellow course among the stars of 2026-12-26): a large white four-pointed star on a navy squircle with gently curved sides, with the S cut out of it. The S is the Oscan letter, mirrored: a zigzag of three strokes, whose lower half is the upper one turned by 180 degrees about the centre of the star. The tips of a second star, turned by 45 degrees, show from behind the first one, with a small gap between them, and eight small four-pointed stars are around it. The two stars are turned to the right by 14 degrees, as the Earth leans on its axis; the S stays straight. Files, in `assets/logo/`: `sidera.svg` is the logo; `sidera-tile-outline-navy.svg` has the star in outline, and `sidera-tile-solid-black.svg` and `sidera-tile-outline-black.svg` have a black squircle. Without the squircle, in one ink: `sidera-solid-*.svg` and `sidera-outline-*.svg`, in navy, black and white; the manuals use `sidera-solid-navy.svg` on the title page, and its small drawing in the running heads. Each has a `-small.svg` for 48 px and below, with a larger, thicker S and no small stars; the outlines blur below 32 px. `sidera-tile-solid-white.svg` has the navy star on a white squircle, for `sidera-windows.ico`, the icon of the Windows binaries (`packaging/winres.sh`). PNGs and `favicon.ico` are made from `sidera.svg` and `sidera-small.svg`. Canvas: https://claude.ai/artifact/9rzYDsgLtbirU1qdYaSynu

## Evidence on Hand

- Modules: CIS hardening of Ubuntu 24.04 and Rocky Linux 9, scoring 100% in OpenSCAP (sidera-module-library).
- No testimonials, customers or benchmarks beyond `test/bench`; none may be invented.

## Product Principles

1. Explicit over implicit: what a course does is visible in its code.
2. Termination and determinism: every course ends and can be replayed.
3. Minimal footprint on targets: sshd and sh, nothing left behind.
4. Destructive steps need an explicit opt-in.
