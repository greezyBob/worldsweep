# Testing

- Prefer behavior, component, and integration tests that exercise public entry points. For APIs, send requests through the actual handler and assert on status codes, response bodies, and observable effects.
- Use real components where practical. Use test doubles at external boundaries when real services, GPUs, or cloud resources would make routine tests slow or unreliable.
- Add focused unit tests for well-defined contracts such as CLI parsing or deterministic run ordering, and for edge cases that are difficult to exercise through a public entry point. Keep existing unit tests that provide useful coverage.
- Avoid testing every helper or asserting how components are wired internally. Test what callers can observe.
