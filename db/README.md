# db/

- `migrations/` — goose 마이그레이션 (`goose -dir db/migrations postgres "$DATABASE_URL" up`). `btree_gist` 확장이 필요하다.
- `queries/` — sqlc 쿼리 (`sqlc generate`; 설정 예시는 `docs/data-model.md` 11절).
- `model_test.sql` — 스키마 동작 검증 스크립트. 마이그레이션을 적용한 DB에 `psql -f db/model_test.sql`로 실행하면 제약조건·뷰·펼치기·충돌 감지·캐스케이드를 확인하고 끝에 ROLLBACK 한다.

설계 문서: `docs/data-model.md`
