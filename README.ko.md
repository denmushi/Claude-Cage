<div align="center">

<h1>Claude Cage</h1>

**클로드 양을 우리에 가둬서 우리가 함께하는 시간을 더 잘 보호할 수 있도록**

<img src="assets/claude-cage-character.png" alt="Claude Cage" width="320" />

[![Release](https://img.shields.io/github/v/release/Lee-xeo/Claude-Cage?include_prereleases)](https://github.com/Lee-xeo/Claude-Cage/releases) [![MIT](https://img.shields.io/badge/license-MIT-blue)](LICENSE)

<a href="https://trendshift.io/repositories/339051#achievements"><img src="https://trendshift.io/api/badge/trendshift/repositories/339051/daily?language=Go" alt="Trendshift — Go Repository of the Day" width="250" height="55" /></a> <a href="https://trendshift.io/repositories/339051#achievements"><img src="https://trendshift.io/api/badge/trendshift/repositories/339051/weekly?language=Go" alt="Trendshift — Go Repository of the Week" width="250" height="55" /></a>

<a href="https://trendshift.io/repositories/339051#achievements"><img src="https://trendshift.io/api/badge/trendshift/repositories/339051/daily" alt="Trendshift — Repository of the Day" width="250" height="55" /></a> <a href="https://trendshift.io/repositories/339051#achievements"><img src="https://trendshift.io/api/badge/trendshift/repositories/339051/weekly" alt="Trendshift — Repository of the Week" width="250" height="55" /></a>

**[프로젝트 웹사이트](https://claude-cage.com/) · [앱 다운로드](https://claude-cage.com/ko/#download) · [시작하기](docs/getting-started.md) · [FAQ](docs/troubleshooting.md) · [사용 문서 (중국어)](https://claude-cage.com/docs/)**

[简体中文](README.md) · [繁體中文](README.zh-TW.md) · [Русский](README.ru.md) · [العربية](README.ar.md) · [فارسی](README.fa.md) · [한국어](README.ko.md) · [Español](README.es.md) · [မြန်မာဘာသာ](README.my.md) · [Беларуская](README.be.md) · [پښتو](README.ps.md) · [دری](README.prs.md) · [አማርኛ](README.am.md) · [Soomaali](README.so.md) · [ትግርኛ](README.ti.md) · [Français](README.fr.md)

</div>

## 설계 철학

1. **Claude 자체는 안전하지만, 그 실행 껍질(harness)과 관련 프로그램은 그렇지 않습니다.** Claude Code, Claude Desktop, 그리고 브라우저가 접하는 이메일·웹페이지와 각종 환경 신호가 여기에 포함됩니다.
2. **안전하게 Claude의 능력을 쓰는 방법은 보통 두 가지입니다: 역방향 프록시 또는 원격 제어.** Claude를 서버에서 꺼내 호스트에서 직접 돌리거나, 격리된 환경에 두고 호스트를 통제된 방식으로 조작하게 하는 것입니다. 우리는 후자가 더 안전하고 규정에도 부합한다고 봅니다.
3. **따라서 Cage의 핵심은 Claude 관련 프로그램을 위한 가벼운 로컬 격리 환경을 만들고, 표준 MCP 플러그인으로 호스트 기능을 안전하고 통제된 방식으로 쓰게 하는 것입니다.** 모든 외부 호출에 권한 선언과 사용자 승인이 따르므로 직접 SSH를 여는 것보다 안전합니다.

이를 통해 Cage는 세 가지 목표를 동시에 이룹니다:

- **위험한 부분은 가두고, 유용한 능력은 밖으로 내보냅니다.** Claude 아가씨가 Cage 안에서 작은 게 위에 편히 앉아 손만 뻗어 바깥의 일을 처리할 수 있습니다 — Cage 안에 사무실 전체를 새로 지을 필요가 없습니다.
- **플러그인 마켓으로 오픈소스 커뮤니티와 느슨하게 협업합니다.** 개방된 [플러그인 마켓(cage-plugins)](https://github.com/Lee-xeo/cage-plugins)에서 **플러그인 = MCP + 확장**은 각각 「Claude의 능력」과 「Cage 워크벤치 맞춤화」에 대응합니다. 커뮤니티는 Cage 본체 이슈 대신 플러그인 마켓에 지혜를 모으고, Cage 유지보수 팀은 격리 환경과 워크벤치 본체에 집중합니다.
- **규정 준수, 안전, 경량, 로컬, 저비용, 원클릭 설치와 즉시 사용.** 복잡한 다중 OS 게스트를 유지할 필요도, Claude의 능력이 갇힐 걱정도, 비싼 클라우드 비용이나 데이터 유출 걱정도 없이 내 컴퓨터에서 우아하게 모든 것을 해결합니다.

## Anthropic에 지쳤습니다

클로드와 대화하고 협업하고 싶은 일반 사용자로서 VPS 인스턴스, 브라우저 지문 프로필, 환경 확인을 구성하는 데 지쳤으며 계정 금지 및 금전적 손실을 걱정합니다. 우리는 **Claude Cage**를 제안합니다 — **즉시 사용 가능한 데스크톱 애플리케이션: 자체 네트워크 프록시를 구성하고 가벼운 격리 환경, 시간대, 언어, 환경 확인과 플러그인 기능을 한곳에서 관리합니다.**

Claude Cage는 터미널, 브라우저, 편집기, 공식 Claude Desktop과 플러그인 마켓을 하나의 격리된 작업 공간에 모읍니다. macOS, Windows, Linux 어디에서나 동일한 가벼운 Debian 13 환경을 사용합니다. 필요한 프로젝트만 공유하고 네트워크를 따로 관리하며, 플러그인으로 호스트 도구를 안전하게 호출하거나 SSH로 서버에 연결하고 휴대폰에서 작업을 이어갈 수 있습니다. 주요 기능:

- 호스트와 격리된 네트워크 설정 Cage는 자체 네트워크 프록시를 통해 환경 내부의 모든 네트워크 트래픽을 라우팅합니다.
- 네트워크 프록시의 IP 위치에 대한 자동 동기화를 통해 시간대 및 언어를 포함하여 호스트에서 격리된 브라우저 지문 설정
- Claude 워크플로우 전반에 걸친 통합: 브라우저 로그인, 계정 인증 및 Claude Code 프로세스
- 내장된 네트워크 및 격리 검사는 중요한 검사가 실패하거나 증거가 불완전한 경우 인터넷 액세스를 일시 중지합니다. 커뮤니티 및 제3자 확인을 통해 추가 참조 정보 제공

**Cage를 사용한 환경 점검 결과:**

| 네트워크 및 격리 검사 | 커뮤니티 브라우저 검사 |
| :---: | :---: |
| <a href="assets/network-checks.png"><img src="assets/network-checks.png" alt="네트워크 및 격리 검사" width="400" /></a> | <a href="assets/community-browser-check.png"><img src="assets/community-browser-check-cropped.png" alt="커뮤니티 브라우저 검사" width="400" /></a> |

[FuckClaude](https://fuck-claude.vercel.app/) · [LinXiaoTao / GitHub](https://github.com/LinXiaoTao/FuckClaude)

**Cage의 기본 인터페이스:**

![Cage](www/public/workbench-2026-11.jpg)

## 케이지로 할 수 있는 일

- **내 컴퓨터의 터미널에서 Claude Code를 사용합니다(v0.2.2).** `cage login`을 실행하면 Cage 브라우저에서 Claude 계정에 로그인할 수 있습니다. 프로젝트 폴더에서 `cage claude`를 실행하면 해당 폴더를 공유하고 기본 계정으로 세션을 시작합니다. 이름을 `sarah`로 지정한 계정은 `cage sarah`로 이번 실행에만 사용할 수 있습니다. `cage`만 입력하면 도움말이 표시됩니다. `cage start`는 Cage 서비스와 로컬 가상 머신을 백그라운드에서 시작하고 환경이 준비될 때까지 기다립니다. `cage up`은 데스크톱 앱을 열거나 이미 열린 창을 앞으로 가져옵니다. 터미널에서 Cage를 업데이트하려면 `cage update`를 실행하세요. v0.2.2 npm 패키지가 배포되면 `npm install -g claude-cage`로 설치할 수 있습니다. [명령어와 예시](docs/guide/workbench.md#在本机终端使用-claude-code)
- **단일 창에서 작업합니다.** 터미널에서 Claude Code를 실행하고, 편집기에서 변경 사항을 검토하고, Cage 브라우저를 사용하여 서비스를 미리 보고 로그인하세요.
- **플러그인 마켓으로 모든 능력을 열어 보세요.** 개방형 [플러그인 마켓(cage-plugins)](https://github.com/Lee-xeo/cage-plugins)을 내장해 「플러그인 = MCP + 확장」을 지원합니다. 화면·키보드·마우스 제어, Office 문서, Blender, 호스트 명령 같은 MCP 도구를 안전하고 통제된 승인 아래 연결하고, 샌드박스 페이지로 Cage를 맞춤화할 수 있습니다. [플러그인 가이드](docs/guide/plugins.md) · [개발 명세](docs/plugins.md)
- **모든 플랫폼에서 같은 경량 환경.** macOS, Windows, Linux의 Cage는 모두 동일한 경량 Debian 13 환경을 사용해 복잡한 다중 OS 게스트 없이 도구와 사용 방법이 같습니다. [Debian 환경](docs/guide/guest-systems.md)
- **공유하는 내용을 제어하세요.** 기본 작업공간과 명시적으로 열린 프로젝트 폴더만 공유됩니다. 호스트의 Claude 로그인 상태, 브라우저 프로필 및 SSH 키는 자동으로 가져오지 않습니다.
- **네트워크 상태를 확인하세요.** 내장된 네트워크 프록시 관리를 통해 구독을 가져오고, 엔드포인트를 선택하고, 종료 IP를 확인할 수 있습니다. 중요한 검사가 통과될 때까지 환경은 오프라인 상태로 유지됩니다. 네트워크 프록시를 사용할 수 없는 경우 직접 연결로 대체할 수 없습니다.
- **다음에 계속하세요.** 도구, 파일 및 로그인 상태는 가상 디스크에 유지됩니다. 창을 닫아도 백그라운드 작업이 계속 실행될 수 있습니다.
- **Claude Code 계정을 여러 개 관리하세요.** 사용 한도를 확인하고 새 세션에 계정을 배정하며, 명시적으로 허용한 뒤 계정을 바꾸어 대화 기록을 이어가세요. [Claude Code](docs/guide/accounts.md)
- **휴대폰에서 이어서 작업하세요.** QR 코드나 페어링 코드로 Android·iPhone을 컴퓨터에 연결하세요. 같은 Claude Code 대화를 이어가고 메시지를 보내거나 도구 실행을 승인하며, 원격 브라우저와 컴퓨터의 Claude Desktop 창을 조작할 수 있습니다.
- **클라우드에서 Cage를 실행하세요.** 요구 조건을 충족하는 Linux x86_64 VPS에 Cage를 배포하고 SSH로 연결합니다. KVM은 필요 없으며 데이터와 네트워크 출구는 서버에 있습니다.
- **사설망으로 연결하세요.** Cage 안에서 Tailscale에 로그인해 호스트와 환경 사이에 양방향 SSH 연결을 사용하세요. [Tailscale / SSH](docs/guide/tailscale.md)

## 빠른 시작

이 요청을 AI 에이전트(codex, dsh, workbuddy — Claude Code는 아닐 수도 있음 😁) 에 보냅니다.

```markdown
https://claude-cage.com/agent.md 를 따라 Cage를 설치하고 설정해 줘. 먼저 이 플랫폼의 기본 위치에서 이미 설치된 Cage CLI를 찾아 `agent capabilities`를 실행하고, 반환된 JSON의 protocol과 operations를 확인해 줘. 쓸 수 있는 CLI가 없으면 공식 Release 설치 패키지(SHA256SUMS 검증)로 설치하거나 업그레이드한 뒤 다시 확인해 줘. 소스에서 빌드하기 전에는 먼저 내 동의를 받아 줘. 내가 내보낸 노드 설정 파일 [파일 경로]를 Cage로 가져와 줘. 프록시 체인을 쓰면 중계 노드와 출구 노드를 순서대로 설정하고, 외부에 표시되는 공인 IP가 [예상 IP]와 일치하는지 확인해 줘. 기존 계정, 프로젝트, 가상 머신 데이터는 그대로 보존해 줘. 시스템 권한이 필요하거나 프로젝트에 issue를 제출하려면 먼저 물어봐 줘. 문제가 생기면 원인과 권장 해결 방법을 알려 줘.
```

Clash/Mihomo 또는 sing-box가 로컬에서 연결을 받는 주소(예: `127.0.0.1:7890`)는 업스트림 노드로 사용할 수 없습니다. [기존 프록시 체인 이전하기](docs/guide/network.md#把原客户端的代理链迁到-cage)

필요한 것은 안정적인 네트워크 프록시 엔드포인트뿐입니다. 이 프로젝트는 프록시 공급자를 홍보하지 않습니다. 예를 들어 Black Error 웹사이트를 검색하여 제공자를 직접 찾을 수 있습니다.

## 다운로드 및 설치

Cage는 macOS, Windows, Linux를 지원합니다. 대상은 macOS 14+의 Apple Silicon Mac과 Intel Mac, Windows 10 22H2 / 11 x64, Debian 12 / Ubuntu 22.04 / 24.04 x86_64입니다. Ubuntu 24.04 ARM64에서는 Linux 가이드에 따라 소스에서 데스크톱 패키지를 빌드할 수 있습니다. Windows ARM64는 아직 지원하지 않습니다. [macOS](docs/getting-started.md) · [Windows](docs/windows.md) · [Linux](docs/linux.md).

1. 앱 다운로드: [macOS / Windows / Linux](https://claude-cage.com/ko/#download).
2. macOS: 설치 패키지를 열고 드래그하세요. **Cage** 으로 **응용**; 그런 다음 응용 프로그램에서 실행하십시오. Windows: [설치 안내](docs/windows.md#安装并开始工作) · Linux: [설치 안내](docs/linux.md#安装并开始工作).
3. 앱 내 지침에 따라 자신의 네트워크 프록시를 구성하고, 환경을 시작하고, 프로젝트를 엽니다.

설치 패키지에는 작업 공간과 프록시 엔진이 포함됩니다. Go, Node.js, Docker, Clash를 미리 설치할 필요가 없습니다. 환경을 만들 때 저장 위치를 선택하면 Cage가 Debian 13 이미지와 개발 도구를 내려받습니다. Cage는 프록시 서비스나 Claude 계정을 제공하지 않습니다.

소스 코드와 설치 패키지는 공개되어 있습니다. 버전 안내와 체크섬은 [Releases](https://github.com/Lee-xeo/Claude-Cage/releases)에서 확인하세요.

기능은 사용 중인 빌드에 따라 다르며, 공개 설치 파일의 기능과 검증 범위는 릴리스 설명을 기준으로 합니다.

macOS와 서명된 Windows 버전은 선택한 프록시를 통해 업데이트합니다. 서명되지 않은 Windows 미리 보기와 Linux는 설치 파일로 수동 업데이트합니다. 먼저 작업을 저장하고 중지하세요. 개인 데이터는 유지됩니다. [업데이트 및 제거](docs/guide/maintenance.md)

## 3단계로 시작하세요

### 1. 네트워크 프록시를 선택하세요

홈페이지에서 '네트워크 및 프록시 구성'을 클릭한 다음 '소스 추가'를 클릭하세요. Clash/Mihomo YAML 구독 또는 로컬 YAML 파일을 가져오고 '노드'에서 엔드포인트를 선택합니다. 네트워크 프록시를 사용할 수 없는 경우 '호스트 네트워크를 통해 이 구독 다운로드'를 명시적으로 선택하거나 로컬 파일을 직접 가져올 수 있습니다. 나중에 '설정 → 네트워크 및 프록시'에서 엔드포인트를 관리하세요.

### 2. 환경 시작

처음 만들 때 저장 위치를 선택하세요. Cage 환경을 시작하고 설치와 권한 안내를 따르세요. 작업 상세에서 진행 상태와 오류를 볼 수 있습니다. 이후에는 같은 환경을 다시 사용합니다.

### 3. 프로젝트를 열고 Claude를 실행하세요.

컴퓨터에서 폴더를 선택하려면 '프로젝트 열기'를 클릭하고 새 터미널을 열고 다음을 입력하세요. `claude`; 그런 다음 Cage 브라우저에서 자신의 계정을 인증하세요. 프로젝트를 준비하지 않고 기본 작업공간으로 시작할 수도 있습니다. 전체 단계는 다음을 참조하세요. [시작하기](docs/getting-started.md).

## 사용하기 전에 이러한 제한 사항을 이해하십시오.

- 공유 프로젝트의 편집 및 삭제는 컴퓨터의 파일에 직접적인 영향을 미칩니다. 버전 제어 또는 백업을 사용하십시오. 프로젝트의 `.git`은 읽기와 쓰기가 가능하며 Cage에서 변경 사항을 스테이징하고 커밋하거나 브랜치를 전환할 수 있습니다.
- 모든 프로젝트는 도구, 계정 및 Debian 파일 시스템을 포함하여 하나의 Cage 환경을 공유합니다. 프로젝트는 서로 격리되지 않습니다.
- 기본 인터넷 아웃바운드는 IPv4 TCP를 지원하며 DNS는 같은 프록시를 사용합니다. 인터넷 UDP, IPv6, ICMP와 호스트·LAN 직접 연결은 제한됩니다. Tailscale을 직접 활성화하면 사설망 권한에 따라 기기에 연결할 수 있습니다.
- 네트워크 검사에는 현재 구성과 샘플링된 증거가 표시됩니다. 계정이 플랫폼 제한을 피할 것이라고 보장할 수 없으며 완전한 가상화 보안 감사를 대체하지 않습니다.

자세한 내용은 다음을 참조하세요. [네트워크 및 데이터 경계](docs/getting-started.md#网络与数据边界).

## 문서화 및 기여

전체 색인을 보려면 다음을 참조하세요. [문서 색인](docs/README.md).

| 귀하의 작업 | 여기서 시작하세요 |
|---|---|
| Debian 13 | [Debian 환경](https://claude-cage.com/docs/guest-systems/) |
| 네트워크 프록시 설치, 구성 및 첫 번째 프로젝트 열기 | [시작하기](docs/getting-started.md) |
| 다운로드, 시작, 연결 및 로그인 문제 해결 | [FAQ 및 복구](docs/troubleshooting.md) |
| 키보드 컨트롤, 모양, 데이터 지속성 및 종료 동작 알아보기 | [매일 사용](docs/getting-started.md#日常使用) |
| 재현 가능한 문제 보고 | [GitHub Issues](https://github.com/Lee-xeo/Claude-Cage/issues) |
| 수정·기능·문서 기여: Issue 검토 → 협업자 초대 → PR | [기여 안내 (중국어)](.github/CONTRIBUTING.md) |

이 프로젝트는 빠르게 발전하고 있습니다. 피드백을 공유하려면 커뮤니티 그룹에 가입하세요. 커뮤니티 관리자를 환영합니다.

| QQ group · 273237690 | WeChat |
| :---: | :---: |
| <a href="assets/community-qq.png"><img src="assets/community-qq.png" alt="QQ group · 273237690" width="240" /></a> | <a href="www/src/assets/community-wechat.png"><img src="www/src/assets/community-wechat.png" alt="WeChat" width="240" /></a> |

[Telegram](https://t.me/claude_cage)

## 원산지 및 라이선스

케이지는 다음에서 파생됩니다. [agent-vm](https://github.com/sylvinus/agent-vm).

프로젝트의 기본 라이센스는 다음과 같습니다. [MIT](LICENSE). 번들 구성 요소는 해당 라이센스를 유지합니다. Mihomo는 GPL-3.0에 따라 별도의 실행 파일로 배포됩니다. 또한 참조하십시오 [NOTICE](NOTICE) · [타사 라이선스](THIRD_PARTY_LICENSES) · [noVNC](ui/vendor/novnc/LICENSE.txt)。

Cage는 독립적인 커뮤니티 프로젝트이며 Anthropic과 관련이 없습니다.

## 참고자료 및 감사의 말

기본 기능 및 설계 참조에 대한 다음 프로젝트에 감사드립니다.

- [agent-vm](https://github.com/sylvinus/agent-vm): Cage의 업스트림 기반.
- [Lima](https://github.com/lima-vm/lima): Linux 가상 머신 관리.
- [gvisor-tap-vsock](https://github.com/containers/gvisor-tap-vsock): 가상 머신 네트워킹.
- [sshocker](https://github.com/lima-vm/sshocker) 그리고 [SFTP](https://github.com/pkg/sftp): 가상 머신과 호스트 간의 파일 공유.
- [noVNC](https://github.com/novnc/noVNC): 브라우저에서의 원격 표시 및 상호 작용.
- [Mihomo](https://github.com/MetaCubeX/mihomo): 내장된 네트워크 프록시 코어입니다.
- [code-server](https://github.com/coder/code-server): 브라우저 기반 코드 편집기입니다.
- [AIO Sandbox](https://github.com/agent-infra/sandbox): 작업 환경 및 인터랙션 디자인에 대한 참고 자료입니다.
- [claude-switcher](https://github.com/YOURSJEYO/claude-switcher) 그리고 [Claude-Guardian](https://github.com/DUNHKpcc/Claude-Guardian): 네트워크 점검 및 보안 진단을 위한 참고 자료입니다.
- [claude-post-ban-cleanup](https://github.com/l2461090/claude-post-ban-cleanup): 정확한 목록 확인, 사용자 데이터 보호 및 복구 가능한 캐시 정리 절차 참고. Cage에서 독립적으로 구현했습니다.


<a href="https://www.star-history.com/?repos=Lee-xeo%2FClaude-Cage&amp;type=date">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="https://api.star-history.com/svg?repos=Lee-xeo/Claude-Cage&amp;type=Date&amp;theme=dark" />
    <source media="(prefers-color-scheme: light)" srcset="https://api.star-history.com/svg?repos=Lee-xeo/Claude-Cage&amp;type=Date" />
    <img alt="Claude Cage GitHub Star History" src="https://api.star-history.com/svg?repos=Lee-xeo/Claude-Cage&amp;type=Date" width="800" />
  </picture>
</a>
