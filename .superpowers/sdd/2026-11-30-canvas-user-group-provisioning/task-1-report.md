# Task 1 Report — Canvas User Group Provisioning

## STATUS
PASS

## Scope

Added only the narrow Task 1 domain contract and tests:

- `backend/internal/service/canvas_group_provisioning.go`
- `backend/internal/service/canvas_group_provisioning_test.go`

The service provides:

- Supported provisioning purposes: `canvas-login` and `canvas-fallback`.
- Positive user-ID validation (`userID <= 0` is rejected).
- Purpose validation before repository access.
- Repository error propagation without wrapping or mutation.
- Validation that repository results are non-nil, match the requested user and purpose, and contain a positive group ID.

The focused unit tests cover successful login and fallback provisioning, zero and negative user IDs, invalid purpose, repository error propagation, invalid repository results, repeated-call input preservation, and exact error preservation.

## Verification

先行红灯运行已发生，原始完整输出未保留；失败原因为 provisioning contract symbols 缺失。

Current green command:

```text
cd backend && go test -tags unit -count=1 ./internal/service -run '.*CanvasGroupProvisioning.*' -v
```

Result:

```text
PASS
ok github.com/Wei-Shaw/sub2api/internal/service 0.040s
```

The repository's `-run 'CanvasGroupProvisioning'` form unexpectedly reported `[no tests to run]` in this environment, so the verified command above uses the explicit `.*CanvasGroupProvisioning.*` regex.

## Commit

Original domain contract commit:

```text
9d888c6c1 feat(canvas): add user group provisioning service
```

The negative-ID test correction is pending in the current working tree and must be committed before Task 1 is marked complete.

## Not run / residual risk

The full `./internal/service` package test suite and broader repository/integration/e2e tests were not run. Repository implementations, transaction behavior, HTTP wiring, and external Canvas integration remain unverified until later tasks.
