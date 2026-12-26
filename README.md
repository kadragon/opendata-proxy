# opendata-proxy

[공공데이터포털](https://data.go.kr)의 문화행사·공공조달 API를 호출하는 서버 간 통신용 프록시입니다.
`x-api-key`로 호출자를 인증하고 요청에 포함된 `serviceKey`는 무시한 뒤 서버에 설정한 서비스 키를 넣습니다.

운영 주소는 Cloudflare Tunnel로 연결한 `https://opendata-proxy.kadragon.work`입니다.
배포 타이머는 15분마다 `main`을 확인하고 CI를 통과한 새 커밋을 배포합니다.
Compose 설정이 바뀌면 [운영 가이드](docs/runbook.md)에 따라 수동으로 배포하세요.

## 프록시 경로

본문 없이 `GET`으로 요청하세요. 쿼리 문자열을 포함한 요청 URI는 최대 8 KiB입니다.
쿼리 문자열 형식이 잘못되면 `400`을 반환합니다. 서버 프로세스 하나가 동시에 처리하는 프록시 요청은 최대 32건입니다. 한도를 넘으면 `429`를 반환합니다.
브라우저의 CORS 요청은 지원하지 않습니다.

문화행사 API는 `https://apis.data.go.kr/B553457/cultureinfo/` 아래의 경로를 그대로 사용합니다.

```bash
curl -H "x-api-key: YOUR_API_KEY" \
  "http://localhost:3000/B553457/cultureinfo/detail2?seq=384565"
```

**공공조달 API 단축 경로**

| 요청 경로 | 공공데이터포털 경로 |
|---|---|
| `/BidPublicInfoService/getBidPblancListInfoServc` | `/1230000/ad/BidPublicInfoService/getBidPblancListInfoServc` |
| `/PubDataOpnStdService/getDataSetOpnStdBidPblancInfo` | `/1230000/ao/PubDataOpnStdService/getDataSetOpnStdBidPblancInfo` |

## 환경 변수

| 변수 | 필수 여부 | 설명 |
|---|---|---|
| `AUTH_API_KEY` | 필수 | 호출자가 `x-api-key` 헤더에 넣을 인증 키 |
| `DATAGOKR_SERVICEKEY` | 필수 | 프록시가 공공데이터포털에 보낼 서비스 키 |
| `PORT` | 선택 | 서버 포트 (기본값 3000, Docker 이미지에서는 8080) |

## 명령어

CI와 같은 Go 버전은 [Dockerfile](Dockerfile)의 `golang` 태그에서 확인하세요.
로컬에서 서버를 실행하기 전에 필수 환경 변수 두 개를 설정하세요.

```bash
go build ./...        # 빌드
go run ./cmd/server   # 로컬 서버 실행
go test ./... -race   # 데이터 경쟁 검사와 전체 테스트
golangci-lint run     # 정적 분석 (golangci-lint v2)
./tools/sweep.sh      # 저장소 규칙 검사
```

## 사용 예시

`GET /health`는 인증 없이 호출할 수 있습니다. 그 외 요청에서는 `YOUR_API_KEY`를 서버의 `AUTH_API_KEY` 값으로 바꾸세요.

```bash
curl -H "x-api-key: YOUR_API_KEY" \
  "http://localhost:3000/PubDataOpnStdService/getDataSetOpnStdBidPblancInfo?numOfRows=10&pageNo=1"

curl -H "x-api-key: YOUR_API_KEY" \
  "http://localhost:3000/BidPublicInfoService/getBidPblancListInfoServc?numOfRows=10&pageNo=1"
```

## 새 API 추가

직접 호출을 허용할 경로와 단축 경로를 등록하는 방법은 [개발 규칙](docs/conventions.md#adding-a-new-proxied-api)을 참고하세요.
