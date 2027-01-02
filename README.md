# opendata-proxy

[공공데이터포털](https://www.data.go.kr)의 문화행사·공공조달 API를 호출하는 서버 간 통신용 프록시입니다.
공공데이터포털 서비스 키는 프록시 서버에만 두고, 호출하는 쪽에는 직접 정한 인증 키만 나눠 줍니다.

- `x-api-key` 헤더로 호출자를 인증합니다.
- 요청에 포함된 `serviceKey`는 무시하고 서버에 설정한 서비스 키를 넣습니다.
- 네트워크 오류와 5xx 응답은 한 번 재시도합니다.
- 응답에 서비스 키가 섞여 있으면 전달하지 않습니다.

누구나 쓸 수 있는 공개 서버는 제공하지 않습니다. 아래 안내에 따라 자신의 서비스 키로 직접 실행하세요.

> **English summary:** A small Go proxy for Korean cultural event and public procurement APIs on
> [data.go.kr](https://www.data.go.kr). It keeps your data.go.kr service key on the server and
> authenticates callers with an `x-api-key` header. There is no public instance: get your own
> service key and run the proxy with Docker as shown below. Licensed under [MIT](LICENSE).

## 서비스 키 발급

1. [공공데이터포털](https://www.data.go.kr)에 가입하고 로그인합니다.
2. 사용할 API의 페이지에서 **활용신청**을 합니다. API마다 따로 신청해야 합니다.
   - [조달청 나라장터 입찰공고정보서비스](https://www.data.go.kr/data/15129394/openapi.do)
   - [조달청 나라장터 공공데이터개방표준서비스](https://www.data.go.kr/data/15058815/openapi.do)
   - 한국문화정보원 한눈에보는문화정보조회서비스: 2027년 1월 2일 현재 포털에서 신청 페이지를 찾을 수 없습니다. 이미 승인받은 키가 없다면 문화행사 API는 쓰지 못할 수 있습니다.
3. 승인되면 마이페이지에서 **일반 인증키(Decoding)** 를 복사합니다. 프록시가 키를 인코딩하므로 Encoding 키를 넣으면 인증에 실패할 수 있습니다.

호출 한도와 이용 조건은 각 API 페이지에서 확인하세요.

## Docker로 실행

Git과 Docker가 필요합니다. 저장소를 받고 환경 변수 파일을 만드세요.

```bash
git clone https://github.com/kadragon/opendata-proxy.git
cd opendata-proxy
install -m 600 proxy.env.example proxy.env
```

`proxy.env`에 값을 채웁니다. Docker는 따옴표도 값으로 읽으므로 따옴표 없이 쓰세요.

| 변수 | 필수 여부 | 설명 |
|---|---|---|
| `AUTH_API_KEY` | 필수 | 호출자가 `x-api-key` 헤더에 넣을 인증 키. `openssl rand -hex 32` 등으로 직접 만듭니다 |
| `DATAGOKR_SERVICEKEY` | 필수 | 공공데이터포털에서 받은 일반 인증키(Decoding) |
| `PORT` | 선택 | 서버 포트. 예제 파일의 `8080`을 그대로 두세요 |

이미지를 빌드하고 실행합니다.

```bash
docker build -t opendata-proxy .
docker run -d --name opendata-proxy \
  --env-file proxy.env \
  -p 127.0.0.1:8080:8080 \
  --read-only --cap-drop ALL --security-opt no-new-privileges \
  --stop-timeout 30 --restart unless-stopped \
  opendata-proxy
```

호스트의 8080 포트를 이미 쓰고 있다면 `-p 127.0.0.1:18080:8080`처럼 앞쪽 포트를 바꾸고, 아래 주소에도 같은 포트를 쓰세요.

공공데이터포털을 호출하지 않고 실행 상태를 확인할 수 있습니다.

```bash
curl http://127.0.0.1:8080/health
# {"status":"ok"}

curl http://127.0.0.1:8080/BidPublicInfoService/getBidPblancListInfoServc
# {"error":"Unauthorized","message":"Invalid or missing x-api-key header"}
```

응답이 다르면 `docker logs opendata-proxy`로 로그를 확인하세요. 값을 바꾼 뒤에는 `docker rm -f opendata-proxy`로 컨테이너를 지우고 `docker run`부터 다시 실행합니다.

위 명령은 같은 컴퓨터에서 오는 요청만 받습니다. 외부에서 호출하려면 HTTPS를 처리하는 리버스 프록시나 터널을 앞에 두세요.

저장소의 `docker-compose.yaml`과 `deploy/`는 관리자의 서버에 맞춘 파일이므로 직접 실행할 때는 쓰지 않습니다.

## 사용 예시

`YOUR_API_KEY`를 `proxy.env`의 `AUTH_API_KEY` 값으로 바꾸세요. 조회 기간 등 필요한 파라미터는 각 API 페이지를 참고하세요.

```bash
curl -H "x-api-key: YOUR_API_KEY" \
  "http://127.0.0.1:8080/B553457/cultureinfo/detail2?seq=384565"

curl -H "x-api-key: YOUR_API_KEY" \
  "http://127.0.0.1:8080/BidPublicInfoService/getBidPblancListInfoServc?numOfRows=10&pageNo=1"

curl -H "x-api-key: YOUR_API_KEY" \
  "http://127.0.0.1:8080/PubDataOpnStdService/getDataSetOpnStdBidPblancInfo?numOfRows=10&pageNo=1"
```

## 프록시 경로

문화행사 API는 `https://apis.data.go.kr/B553457/cultureinfo/` 아래의 경로를 그대로 사용합니다.
공공조달 API는 다음 단축 경로만 지원합니다.

| 요청 경로 | 공공데이터포털 경로 |
|---|---|
| `/BidPublicInfoService/getBidPblancListInfoServc` | `/1230000/ad/BidPublicInfoService/getBidPblancListInfoServc` |
| `/PubDataOpnStdService/getDataSetOpnStdBidPblancInfo` | `/1230000/ao/PubDataOpnStdService/getDataSetOpnStdBidPblancInfo` |

- `GET /health`를 제외한 모든 요청에 `x-api-key`가 필요합니다.
- 본문 없이 `GET`으로 요청하세요. 쿼리 문자열을 포함한 요청 URI는 최대 8 KiB입니다.
- 쿼리 문자열 형식이 잘못되면 `400`을 반환합니다.
- 서버 프로세스 하나가 동시에 처리하는 프록시 요청은 최대 32건입니다. 한도를 넘으면 `429`를 반환합니다.
- 브라우저의 CORS 요청은 지원하지 않습니다.

## 개발과 기여

빌드·테스트 명령과 새 API를 제안하는 방법은 [CONTRIBUTING.md](CONTRIBUTING.md)에 있습니다.
코드 구조는 [docs/architecture.md](docs/architecture.md), 관리자 서버의 운영 절차는 [docs/runbook.md](docs/runbook.md#production-on-k-server)를 참고하세요.

## 라이선스

[MIT License](LICENSE)로 배포합니다. 프록시로 받은 데이터에는 공공데이터포털과 각 제공 기관의 이용 조건이 적용됩니다.
