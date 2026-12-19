---
name: verify-skill-web
description: Check whether the private Skill Hub repository has a runnable target that can be verified through its real user surface. Use when asked to verify this project; stop with a concrete readiness report while the repository contains only specifications and no application.
---

# Verify the private Skill Hub

This skill currently acts only as a readiness gate. The repository has specifications but no runnable application. Do not invent launch commands, routes, selectors, credentials, or evidence for an application that does not exist.

## Launch

There is no verified application launch. A runnable target is established only after an implementation ticket delivers a start command and a real user-facing path that can be exercised from an empty persistent directory.

Run the read-only readiness check from the repository root:

```powershell
pwsh -NoProfile -File .agents/skills/verify-skill-web/scripts/check-readiness.ps1
```

Exit code `2` means no runnable implementation is present. Stop and report the missing target; do not continue as if an app were available.

Exit code `3` means implementation artifacts now exist but this bootstrap skill has not yet been replaced with a launch contract proved against them. Stop and complete the verification skill from the real repository before driving anything.

## Doctor

The readiness check is not an application doctor. It answers only whether this repository can have a real-app verification recipe yet.

Do not claim the app is healthy, reachable, authenticated, or isolated from this check. Once a runnable target exists, replace this section with one read-only check for the real instance: process identity, build or version, owned port, and valid authentication.

## Drive

No application journey can be driven from the current repository. The planned web journeys are not proof that routes, controls, or APIs exist. Never substitute a synthetic server, a mock page, or a test-only endpoint for the missing product.

The only command currently supported is the readiness check above. It accepts no credentials and makes no network requests.

## Evidence

Record the readiness command, its output, and its exit code. State that the result establishes only "no runnable target" or "implementation needs a completed verification contract".

Never present this evidence as verification of login, Skill management, sharing, backup, or deployment behavior. Those require driving the real built application and capturing the resulting state.

## Cleanup

The readiness check creates no processes, data directories, or temporary state, so cleanup is not required.

## Replacing this bootstrap

When an implementation exists, interview it before replacing this skill. Establish its actual surface, start command, readiness condition, driving harness, observable evidence, and isolation model. Seed the feature map from implemented user-facing features and run one complete journey before treating the replacement as a verification skill.
