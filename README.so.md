<div align="center">

<h1>Claude Cage</h1>

**Ku hay Miss Claude qafis, si aan si wanaagsan u ilaalin karno waqtigeena wada jirka ah**

<img src="assets/claude-cage-character.png" alt="Claude Cage" width="320" />

[![Release](https://img.shields.io/github/v/release/Lee-xeo/Claude-Cage?include_prereleases)](https://github.com/Lee-xeo/Claude-Cage/releases) [![MIT](https://img.shields.io/badge/license-MIT-blue)](LICENSE)

<a href="https://trendshift.io/repositories/339051#achievements"><img src="https://trendshift.io/api/badge/trendshift/repositories/339051/daily?language=Go" alt="Trendshift — Go Repository of the Day" width="250" height="55" /></a> <a href="https://trendshift.io/repositories/339051#achievements"><img src="https://trendshift.io/api/badge/trendshift/repositories/339051/weekly?language=Go" alt="Trendshift — Go Repository of the Week" width="250" height="55" /></a>

<a href="https://trendshift.io/repositories/339051#achievements"><img src="https://trendshift.io/api/badge/trendshift/repositories/339051/daily" alt="Trendshift — Repository of the Day" width="250" height="55" /></a> <a href="https://trendshift.io/repositories/339051#achievements"><img src="https://trendshift.io/api/badge/trendshift/repositories/339051/weekly" alt="Trendshift — Repository of the Week" width="250" height="55" /></a>

**[Mareegta mashruuca](https://claude-cage.com/) · [Soo dejiso abka](https://claude-cage.com/so/#download) · [Bilaabidda](docs/getting-started.md) · [FAQ](docs/troubleshooting.md) · [Hagaha isticmaalka (Shiine)](https://claude-cage.com/docs/)**

[简体中文](README.md) · [繁體中文](README.zh-TW.md) · [Русский](README.ru.md) · [العربية](README.ar.md) · [فارسی](README.fa.md) · [한국어](README.ko.md) · [Español](README.es.md) · [မြန်မာဘာသာ](README.my.md) · [Беларуская](README.be.md) · [پښتو](README.ps.md) · [دری](README.prs.md) · [አማርኛ](README.am.md) · [Soomaali](README.so.md) · [ትግርኛ](README.ti.md) · [Français](README.fr.md)

</div>

## Falsafadda naqshadaynta

1. **Claude laftiisu waa ammaan, laakiin galka shaqada (harness) iyo barnaamijyada la xiriira ma aha** — oo ay ku jiraan Claude Code, Claude Desktop, iyo iimayllada, boggaga webka iyo calaamadaha deegaanka ee biraawsarku helo.
2. **Si ammaan ah loogu adeegsado awoodda Claude waxaa badanaa jira laba waddo: reverse proxy ama xakamaynta fog** — in Claude laga soo saaro server oo si toos ah loogu socodsiiyo kombiyuutarka martigeliyaha, ama in lagu meeleeyo deegaan go’doonsan oo uu si xakamaysan ugu maamulo martigeliyaha. Waxaan aaminsannahay in waddada labaad ay ka ammaan badan tahay kana waafaqsan tahay xeerarka.
3. **Sidaa darteed fikradda asaasiga ah ee Cage waa in barnaamijyada Claude loo dhiso deegaan maxalli ah oo fudud oo go’doonsan, kadibna iyadoo loo marayo plugins MCP oo heer-caalami ah uu Claude si ammaan ah oo xakamaysan u isticmaalo kombiyuutarkaaga** — iyadoo leh oggolaansho cad iyo xaqiijinta isticmaalaha, kana ammaan badan SSH toos ah.

Habkan Cage wuxuu hal mar ku xaqiijiyaa saddex yool:

- **Xir qaybta khatarta ah, fur awoodda faa’iidada leh.** Marwo Claude waxay si nabad ah ugu fadhiisataa carsaanyadeeda yar gudaha Cage, gacanta ayayna u soo taagtaa si ay u qabato shaqada dibadda — iyadoon loo baahnayn in xafiis dhan dib loogu dhiso gudaha Cage.
- **Iskaashi ka madax-bannaan bulshada open-source iyadoo loo marayo suuqa plugins-ka.** [Suuqa plugins-ka furan (cage-plugins)](https://github.com/Lee-xeo/cage-plugins), **plugin = MCP + fidinta**: MCP waxay bixisaa awoodda Claude, fidintuna waxay habaysaa Cage. Bulshadu waxay ku biirisaa qalabka iyo boggaga suuqa plugins-ka halkii ay buuxin lahayd liiska issues-ka Cage, kooxda Cage-na waxay diiradda saartaa xudunta barnaamijka.
- **Waafaqsan xeerarka, ammaan, fudud, maxalli ah, qiimo jaban oo hal gujin diyaar ku ah.** Looma baahna in la dayactiro nidaamyo marti oo badan oo adag, looma walwalo in awoodda Claude xaddidanto, mana jiraan kharashyo cloud oo qaali ah ama halis xog — wax walba si qurux badan ayay kombiyuutarkaaga ugu shaqeeyaan.

## Waan ka daalnay Anthropic

Isticmaalayaasha caadiga ah ee raba inay la hadlaan Claude, waanu ka daalnay habaynta tusaalooyinka VPS, sawirka faraha browserka, iyo hubinta deegaanka, anagoo ka walwalsanayn xayiraadaha akoonnada iyo khasaaraha maaliyadeed. Waxaan soo bandhigaynaa **Claude Cage** — **codsi desktop diyaar u ah in la isticmaalo: habayso wakiilkaaga shabakadda oo maamul deegaankaaga go'doonsan ee fudud, aagga wakhtiga, luqadda, hubinta deegaanka iyo plugins-ka hal meel.**

Claude Cage wuxuu terminalka, biraawsarka, tafatiraha, Claude Desktop-ka rasmiga ah iyo suuqa plugins-ka ku mideeyaa hal goob shaqo oo go’doonsan. macOS, Windows iyo Linux dhammaantood waxay isticmaalaan isla deegaan fudud oo Debian 13 ah. Wadaag mashaariicda aad doorato, shabakadda si gaar ah u maamul, qalabka kombiyuutarka si ammaan ah ugu adeegso plugins, serverkaaga SSH ku xir, hawlahana telefoonka ka sii wad. Astaamaha ugu waaweyn:

- Dejinta shabakada oo ka go'an martigeliyaha; Dariiqyada qafisku waxay maraa dhammaan taraafikada shabakada gudaha deegaankeeda iyada oo u sii marinaysa wakiilkeeda shabakadeeda
- Dejinta faraha browserka ee ka go'doon martigeliyaha, oo ay ku jiraan aaga wakhtiga iyo luqadda, oo leh si toos ah ula mid ah goobta wakiilka shabakada
- Isku dhafka inta lagu jiro socodka shaqada Claude: soo gelida browserka, oggolaanshaha akoontiga, iyo nidaamka Claude Code
- Shabakad la dhisay iyo jeegaga go'doominta ayaa hakiya gelitaanka intarneedka marka hubinta muhiimka ahi ay fashilmaan ama caddayntu aanay dhammaystirnayn; jeegaga bulshada iyo qolo saddexaad waxay bixiyaan macluumaad tixraac dheeraad ah

**Natiijooyinka hubinta deegaanka ee Cage:**

| Hubinta shabakadda iyo go’doominta | Hubinta biraawsarka ee bulshada |
| :---: | :---: |
| <a href="assets/network-checks.png"><img src="assets/network-checks.png" alt="Hubinta shabakadda iyo go’doominta" width="400" /></a> | <a href="assets/community-browser-check.png"><img src="assets/community-browser-check-cropped.png" alt="Hubinta biraawsarka ee bulshada" width="400" /></a> |

[FuckClaude](https://fuck-claude.vercel.app/) · [LinXiaoTao / GitHub](https://github.com/LinXiaoTao/FuckClaude)

**Interface ugu weyn ee Cage:**

![Cage](www/public/workbench-2026-11.jpg)

## Maxaad ku samayn kartaa Cage

- **Claude Code ka isticmaal terminalka kombiyuutarkaaga (v0.2.2).** `cage login` wuxuu furaa biraawsarka Cage si aad u gasho koontadaada Claude. Ku qor `cage claude` galka mashruuca si aad galkaas ula wadaagto Cage oo aad kulan ugu bilowdo koontada caadiga ah. Haddii aad koonto u bixisay `sarah`, ku qor `cage sarah` si aad koontadaas u isticmaasho markan oo keliya. Amarka `cage` oo keliya wuxuu muujiyaa caawimada. `cage start` wuxuu gadaal ka bilaabaa adeegga Cage iyo mashiinka dalwadda ah ee kombiyuutarkaaga, wuxuuna sugaa ilaa deegaanku diyaar noqdo. `cage up` wuxuu furaa barnaamijka Cage ama wuxuu soo hormariyaa daaqaddiisa furan. Si aad Cage uga cusboonaysiiso terminalka, socodsii `cage update`. Marka xirmada npm ee v0.2.2 la daabaco, ku rakib `npm install -g claude-cage`. [Amarro iyo tusaalooyin](docs/guide/workbench.md#在本机终端使用-claude-code)
- **Ka shaqee hal daaqad.** Orod Claude Code gudaha terminalka, dib u eeg isbeddelada tifaftiraha, oo isticmaal browserka Cage si aad u aragto adeegyada oo aad u soo gasho.
- **Fur dhammaan awoodaha adigoo adeegsanaya suuqa plugins-ka.** [Suuqa plugins-ka furan (cage-plugins)](https://github.com/Lee-xeo/cage-plugins) ee «plugin = MCP + fidinta» wuxuu u ogolaadaa Claude inuu si ammaan ah oo la xakameeyo u adeegsado qalabka kombiyuutarkaaga (shaashadda iyo kiiboodhka/jiirka, faylasha Office, Blender, amarro) kuna daro boggag gaar ah Cage iyadoo leh oggolaansho cad iyo xaqiijinta nidaamka. [Hagaha plugins-ka](docs/guide/plugins.md) · [Tilmaanta horumarinta](docs/plugins.md)
- **Hal deegaan oo fudud dhammaan nidaamyada.** Cage wuxuu macOS, Windows iyo Linux ku isticmaalaa isla deegaanka fudud ee Debian 13 isagoon u baahnayn nidaamyo marti oo badan oo adag, isla qalabka iyo isla habka shaqada. [Deegaanka Debian](docs/guide/guest-systems.md)
- **Xakamee waxa aad wadaagto.** Kaliya goobta shaqada ee caadiga ah iyo galka mashruuca ee si cad loo furay ayaa la wadaagaa. Xaaladda soo galitaanka Claude ee martida loo yahay, boggaga browserka, iyo furayaasha SSH si toos ah looma soo dejiyo.
- **Eeg heerka shabakadaada** Maaraynta wakiilnimada shabakada ee ku dhex jirta ayaa kuu ogolaanaysa inaad soo dejiso rukunsiyada, dooro meelaha dhamaadka, oo aad hubiso IP-ga ka baxa. Deegaanku internetka kuma xirmayo ilaa hubinnada muhiimka ahi ay si guul leh u gudbaan. Haddii wakiillada shabakadu maqan tahay, ma dhacayso xiriir toos ah.
- **Sii wad marka xigta** Qalabka, faylalka, iyo xaaladda gelitaanku waxay ku sii jiraan saxanka casriga ah. Hawlaha asalka ahi waxay sii socon karaan markaad daaqadda xidhid.
- **Maamul akoonno badan oo Claude Code ah.** Eeg qoondada, u qoondee akoonno kulammada cusub, kuna beddel akoonka oggolaansho cad si aad taariikhda u sii wadato. [Claude Code](docs/guide/accounts.md)
- **Telefoonka ka sii wad.** Android ama iPhone ku lammaani kombiyuutarka adigoo adeegsanaya QR ama koodhka lammaaninta. Sii wad isla wada sheekaysiyada Claude Code, dir farriimo, oggolow qalabka, isticmaalna biraawsarka fog ama daaqadda Claude Desktop ee kombiyuutarka.
- **Cage ku socodsii daruurta.** SSH kaga xirmo Cage lagu rakibay VPS ku habboon oo Linux x86_64 ah, adigoon u baahnayn KVM. Xogta iyo halka shabakadu ka baxdo waxay ku yaallaan serverka.
- **Ku xidh shabakad gaar ah.** Gudaha Cage ka gal Tailscale si martigeliyaha iyo deegaanku SSH ugu xidhmaan labada jiho. [Tailscale / SSH](docs/guide/tailscale.md)

## Bilaw degdeg ah

U dir codsigan wakiilkaaga AI (codex, dsh, workbuddy - malaha maaha Claude Code 😁):

```markdown
Ku rakib oo habee Cage adigoo raacaya https://claude-cage.com/agent.md. Marka hore ka raadi Cage CLI horay loo rakibay goobta caadiga ah ee madalkan, socodsii `agent capabilities`, kana hubi protocol iyo operations JSON-ka la soo celiyay. Haddii aanu jirin CLI la isticmaali karo, ku rakib ama ku cusboonaysii xirmo rasmi ah oo Release ah (adigoo hubinaya SHA256SUMS), kadibna mar kale hubi. Ka hor intaadan ka dhisin koodhka isha, ogolaanshahayga weydii. Cage ku soo geli habaynta node-ka aan ku dhoofiyay [jidka faylka]. Haddii aan isticmaalo silsilad proxy, marka hore habee node-ka dhexdhexaadka ah, ka dibna kan bixitaanka. Hubi in IP-ga guud ee bixitaanku yahay [IP-ga la filayo]. Ilaali xisaabaadka, mashaariicda iyo xogta mashiinka farsamada ee hadda jira. I weydii ka hor tallaabo kasta oo u baahan ogolaansho nidaam, ama ka hor intaadan issue u gudbin mashruuca; haddii dhibaato timaado, ii sheeg sababta iyo xalka la soo jeediyay.
```

Cinwaanka maxalliga ah ee Clash/Mihomo ama sing-box ku qaabilo xiriirrada, sida `127.0.0.1:7890`, looma adeegsan karo node-ka sare. [U soo wareeji silsiladda proxy-ga](docs/guide/network.md#把原客户端的代理链迁到-cage)

Waxa kaliya ee aad u baahan tahay waa barta ugu dambeysa ee wakiil shabakad la isku halayn karo. Mashruucani ma dalacsiinayo bixiye wakiil; Waxaad heli kartaa bixiye laftaada, tusaale ahaan adoo raadiya shabakada qaladka madow.

## Soo deji oo rakib

Cage wuxuu taageeraa macOS, Windows iyo Linux: Apple Silicon iyo Intel Mac oo leh macOS 14+, Windows 10 22H2 / 11 x64 iyo Debian 12 / Ubuntu 22.04 / 24.04 x86_64. Ubuntu 24.04 ARM64, waxaad xirmada desktop-ka ka dhisi kartaa koodhka isha adigoo raacaya hagaha Linux. Windows ARM64 weli lama taageero. [macOS](docs/getting-started.md) · [Windows](docs/windows.md) · [Linux](docs/linux.md).

1. Soo dejiso abka: [macOS / Windows / Linux](https://claude-cage.com/so/#download).
2. macOS: Fur xirmada rakibaadda oo jiid **Cage** galay **Codsiyada**; ka dibna ka bilow Applications. Windows: [Hagaha rakibidda](docs/windows.md#安装并开始工作) · Linux: [Hagaha rakibidda](docs/linux.md#安装并开始工作).
3. Raac tilmaamaha app-ka si aad u habayso wakiilkaaga shabakad, bilaw deegaanka, oo aad u furto mashruuc.

Rakibuhu wuxuu ka kooban yahay goobta shaqada iyo matoorka proxy-ga. Uma baahnid inaad horay u rakibto Go, Node.js, Docker ama Clash. Markaad deegaanka abuurayso, dooro goobta kaydinta; Cage wuxuu soo dejiyaa sawirka Debian 13 iyo qalabka horumarinta. Cage ma bixiyo adeeg proxy ama akoon Claude.

Koodhka isha iyo rakibayaashu waa dadweyne. Qoraallada noocyada iyo checksum-yada ka eeg [Releases](https://github.com/Lee-xeo/Claude-Cage/releases).

Awooduhu waxay ku xiran yihiin build-ka la isticmaalayo; awoodaha iyo xadka tijaabada rakibaha dadweynaha waxay ku qoran yihiin qoraalka sii-deynta.

macOS iyo Windows saxeexan waxay ku cusboonaadaan proxy-ga la doortay. Windows preview aan saxeexnayn iyo Linux gacanta ayaa loogu cusboonaysiiyaa rakibaha. Marka hore kaydi oo jooji hawlaha; xogta shakhsiga ah waa la hayaa. [Cusboonaysiin iyo saarid](docs/guide/maintenance.md)

## Ku bilow saddex tallaabo

### 1. Dooro wakiil shabakad

Bogga guriga, dhagsii 'Configure network and proxy', ka dibna 'Ku dar isha'. Soo rar isdiiwaangelinta Clash/Mihomo YAML ama faylka YAML maxalli ah, oo dooro dhammaadka hoosta 'Nodes'. Haddii aysan jirin wakiil shabakadeed, waxaad si cad u dooran kartaa 'Soo deji rukuntan iyada oo loo marayo shabakadda martida loo yahay', ama si toos ah u soo deji faylka maxalliga ah. Ka dib, maamul meelaha dhamaadka ee hoos yimaada 'Settings → Network and proxy'.

### 2. Bilow deegaanka

Marka ugu horreysa dooro goobta kaydinta. Bilow deegaanka Cage oo raac rakibidda iyo oggolaanshaha. Horumarka iyo khaladaadku waxay ka muuqdaan faahfaahinta hawsha. Bilowga dambe wuxuu isticmaalaa isla deegaanka.

### 3. Fur mashruuc oo maamul Claude

Guji 'Mashruuca Furan' si aad u dooratid galka kombiyuutarka kaaga, fur terminal cusub, oo gal `claude`; dabadeed ogolaw akoonkaaga browserka Cage. Waxaad sidoo kale ku bilaabi kartaa goobta shaqada ee caadiga ah adigoon diyaarin mashruuc. Tallaabooyinka buuxa, eeg [Bilaabidda](docs/getting-started.md).

## Fahmo xadkan ka hor intaanad isticmaalin

- Wax ka beddelka iyo tirtiridda mashaariicda la wadaago waxay si toos ah u saameeyaan faylasha kombiyuutarka kaaga. Isticmaal xakamaynta nooca ama kaydinta. Galka `.git` ee mashruuca waa la akhriyi karaa lana qori karaa; Cage gudaheeda waxaad ku diyaarin kartaa isbeddelada, samayn kartaa commits, kuna beddeli kartaa branches.
- Dhammaan mashruucyada waxay wadaagaan hal deegaan Cage, oo ay ku jiraan qalabkeeda, xisaabaadka, iyo nidaamka faylka Debian. Mashruucyadu maaha kuwo midba midka kale ka soocan.
- Sida caadiga ah bixitaanka internetku wuxuu taageeraa IPv4 TCP, DNS-na isla proxy-ga ayuu maraa. UDP, IPv6 iyo ICMP dadweyne iyo xidhiidh toos ah oo martigeliye ama LAN ah waa xaddidan yihiin. Markaad si cad u hawlgeliso Tailscale, gelitaanka aaladuhu wuxuu raacaa oggolaanshaha shabakadda gaarka ah.
- Jeegaga shabakada waxay tusinaysaa qaabka hadda jira iyo cadaymaha la muunada ah. Ma dammaanad qaadi karaan in akoonku uu ka fogaanayo xannibaadaha goobta, mana beddelaan xisaab-xidhka amniga oo dhammaystiran.

Faahfaahinta, eeg [Xuduudaha shabakada iyo xogta](docs/getting-started.md#网络与数据边界).

## Dukumentiyada iyo wax ku biirinta

Si aad u hesho tusmada buuxda, eeg [Tusmada dhokumentiyada](docs/README.md).

| Hawshaada | Halkan ka bilow |
|---|---|
| Debian 13 | [Deegaanka Debian](https://claude-cage.com/docs/guest-systems/) |
| Ku rakib, habee wakiil shabakad, oo fur mashruucaaga ugu horreeya | [Bilaabidda](docs/getting-started.md) |
| Xallinta soo dejinta, bilaabista, isku xidhka, iyo soo gelista | [FAQ iyo soo kabashada](docs/troubleshooting.md) |
| Baro kontaroolada kiiboodhka, muuqaalka, adkaysiga xogta, iyo habdhaqanka bixista | [Isticmaalka maalinlaha ah](docs/getting-started.md#日常使用) |
| Ka warbixi arrin dib loo soo saari karo | [GitHub Issues](https://github.com/Lee-xeo/Claude-Cage/issues) |
| Ku biiri sixid, hawl cusub ama dukumenti: dib-u-eegista Issue → martiqaadka wada-shaqeeyaha → PR | [Hagaha wax-ku-biirinta (Shiine)](.github/CONTRIBUTING.md) |

Mashruucu si xawli ah ayuu u socdaa. Ku biir kooxda bulshada si aad ula wadaagto jawaab celinta; ilaaliyayaasha bulshada waa la soo dhawaynayaa.

| QQ group · 273237690 | WeChat |
| :---: | :---: |
| <a href="assets/community-qq.png"><img src="assets/community-qq.png" alt="QQ group · 273237690" width="240" /></a> | <a href="www/src/assets/community-wechat.png"><img src="www/src/assets/community-wechat.png" alt="WeChat" width="240" /></a> |

[Telegram](https://t.me/claude_cage)

## Asalka iyo shatiga

Qafis waxaa laga soo qaatay [agent-vm](https://github.com/sylvinus/agent-vm).

Shatiga ugu weyn ee mashruuca waa [MIT](LICENSE). Qaybaha xidhxidhan waxay haystaan ​​shatiyadooda. Mihomo waxaa loo qaybiyaa sidii mid gaar ah oo la fulin karo iyadoo hoos timaada GPL-3.0. Sidoo kale arag [NOTICE](NOTICE) · [Shatiyada xisbiga saddexaad](THIRD_PARTY_LICENSES) · [noVNC](ui/vendor/novnc/LICENSE.txt)。

Cage waa mashruuc bulsho oo madax banaan oo aan xidhiidh la lahayn Anthropic.

## Tix-raac iyo mahadnaq

Waad ku mahadsan tahay mashaariicda soo socota ee kartida aasaasiga ah iyo tixraacyada naqshadeynta:

- [agent-vm](https://github.com/sylvinus/agent-vm): aasaaska sare ee Cage.
- [Lima](https://github.com/lima-vm/lima): Maareynta mashiinka farsamada ee Linux.
- [gvisor-tap-vsock](https://github.com/containers/gvisor-tap-vsock): isku xirka mashiinka farsamada.
- [sshocker](https://github.com/lima-vm/sshocker) iyo [SFTP](https://github.com/pkg/sftp): wadaagista faylka u dhexeeya mashiinka farsamada iyo martigeliyaha.
- [noVNC](https://github.com/novnc/noVNC): soo bandhigida fog iyo isdhexgalka browserka.
- [Mihomo](https://github.com/MetaCubeX/mihomo):-ku-xidhan xudunta wakiilnimada.
- [code-server](https://github.com/coder/code-server): tifaftiraha koodhka ku salaysan browserka.
- [AIO Sandbox](https://github.com/agent-infra/sandbox): tixraacyada jawiga shaqada iyo naqshadeynta isdhexgalka.
- [claude-switcher](https://github.com/YOURSJEYO/claude-switcher) iyo [Claude-Guardian](https://github.com/DUNHKpcc/Claude-Guardian): tixraacyada hubinta shabakada iyo ogaanshaha amniga.
- [claude-post-ban-cleanup](https://github.com/l2461090/claude-post-ban-cleanup): tixraac loogu talagalay tirakoob sax ah, ilaalinta xogta iyo nadiifinta kaydka oo dib loo soo celin karo; Cage ayaa si madax-bannaan u hirgeliyey.


<a href="https://www.star-history.com/?repos=Lee-xeo%2FClaude-Cage&amp;type=date">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="https://api.star-history.com/svg?repos=Lee-xeo/Claude-Cage&amp;type=Date&amp;theme=dark" />
    <source media="(prefers-color-scheme: light)" srcset="https://api.star-history.com/svg?repos=Lee-xeo/Claude-Cage&amp;type=Date" />
    <img alt="Claude Cage GitHub Star History" src="https://api.star-history.com/svg?repos=Lee-xeo/Claude-Cage&amp;type=Date" width="800" />
  </picture>
</a>
