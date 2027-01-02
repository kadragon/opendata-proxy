# 기여 안내

> **English:** Issues and pull requests are welcome in Korean or English. Never include service
> keys, auth keys or tokens. Open an issue before adding a new API, and run the checks below
> before opening a pull request.

## 키를 올리지 마세요

이슈, PR, 커밋, 로그, 스크린샷에 `DATAGOKR_SERVICEKEY`, `AUTH_API_KEY`, 터널 토큰을 넣지 마세요.
요청 URL을 붙일 때는 `serviceKey` 값을 지우세요. 키가 공개됐다면 글을 지우는 것만으로는 부족하니 바로 재발급하거나 교체하세요.

## 개발 환경

- [Dockerfile](Dockerfile)의 `golang` 태그와 같은 버전의 Go
- [golangci-lint](https://golangci-lint.run) v2
- Python 3 (스크립트 테스트)
- [lefthook](https://lefthook.dev) (선택. `lefthook install`을 실행하면 커밋할 때 검사합니다)

```bash
go build ./...                               # 빌드
go test ./... -race                          # 전체 테스트와 데이터 경쟁 검사
golangci-lint run ./...                      # 정적 분석
./tools/sweep.sh                             # 저장소 규칙 검사
python3 -B -m unittest discover -s deploy    # 배포 스크립트 테스트
python3 -B -m unittest discover -s tools     # 규칙 검사 스크립트 테스트
```

테스트는 공공데이터포털을 호출하지 않으므로 실제 키가 필요 없습니다.
로컬에서 서버를 실행하려면 `AUTH_API_KEY`와 `DATAGOKR_SERVICEKEY`를 설정하고 `go run ./cmd/server`를 실행하세요. 기본 포트는 3000입니다.

## 새 API 제안

먼저 이슈를 열어 다음 내용을 알려 주세요.

- 공공데이터포털의 API 페이지 주소
- `apis.data.go.kr` 뒤에 오는 경로와 필요한 오퍼레이션 이름
- 사용하려는 목적

추가하기로 정해지면 [개발 규칙](docs/conventions.md#adding-a-new-proxied-api)에 따라 구현하세요. 경로 테스트와 README의 경로 설명을 함께 고쳐 주세요.

## PR 보내기

- `main`에서 브랜치를 만들고 PR 하나에는 한 가지 변경만 담아 주세요.
- 동작을 바꿨다면 테스트를 추가하세요. 위 검사를 모두 통과해야 합니다.
- `main`에 병합된 커밋은 관리자의 서버에 자동으로 배포되므로 병합은 관리자가 합니다.

기여한 코드는 이 저장소의 [MIT License](LICENSE)로 배포됩니다.
