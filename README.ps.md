<div align="center">

<h1>Claude Cage</h1>

**مس کلاډ په پنجره کې وساتئ، نو موږ کولی شو خپل وخت په ګډه خوندي کړو**

<img src="assets/claude-cage-character.png" alt="Claude Cage" width="320" />

[![Release](https://img.shields.io/github/v/release/Lee-xeo/Claude-Cage?include_prereleases)](https://github.com/Lee-xeo/Claude-Cage/releases) [![MIT](https://img.shields.io/badge/license-MIT-blue)](LICENSE)

<a href="https://trendshift.io/repositories/339051#achievements"><img src="https://trendshift.io/api/badge/trendshift/repositories/339051/daily?language=Go" alt="Trendshift — Go Repository of the Day" width="250" height="55" /></a> <a href="https://trendshift.io/repositories/339051#achievements"><img src="https://trendshift.io/api/badge/trendshift/repositories/339051/weekly?language=Go" alt="Trendshift — Go Repository of the Week" width="250" height="55" /></a>

<a href="https://trendshift.io/repositories/339051#achievements"><img src="https://trendshift.io/api/badge/trendshift/repositories/339051/daily" alt="Trendshift — Repository of the Day" width="250" height="55" /></a> <a href="https://trendshift.io/repositories/339051#achievements"><img src="https://trendshift.io/api/badge/trendshift/repositories/339051/weekly" alt="Trendshift — Repository of the Week" width="250" height="55" /></a>

**[د پروژې ویب پاڼه](https://claude-cage.com/) · [اپلیکیشن ډاونلوډ کړئ](https://claude-cage.com/ps/#download) · [پیل کول](docs/getting-started.md) · [FAQ](docs/troubleshooting.md) · [د کارولو لارښود (په چینایي)](https://claude-cage.com/docs/)**

[简体中文](README.md) · [繁體中文](README.zh-TW.md) · [Русский](README.ru.md) · [العربية](README.ar.md) · [فارسی](README.fa.md) · [한국어](README.ko.md) · [Español](README.es.md) · [မြန်မာဘာသာ](README.my.md) · [Беларуская](README.be.md) · [پښتو](README.ps.md) · [دری](README.prs.md) · [አማርኛ](README.am.md) · [Soomaali](README.so.md) · [ትግርኛ](README.ti.md) · [Français](README.fr.md)

</div>

## د ډیزاین فلسفه

1. **پخپله Claude خوندي دی، خو د هغه د اجرا چوکاټ (harness) او اړوند پروګرامونه نه دي** — لکه Claude Code، Claude Desktop، او هغه برېښنالیکونه، وېبپاڼې او چاپېریالي نښې چې براوزر یې ترلاسه کوي.
2. **په خوندي ډول د Claude له وړتیاوو د ګټې اخیستنې لپاره عموماً دوه لارې شته: ریورس پراکسي یا له لرې کنټرول** — یا Claude له سرور څخه راوباسئ او نېغ په کوربه کمپیوټر یې وچلوئ، یا یې په جلا چاپېریال کې ځای پر ځای کړئ چې له هغه ځایه کوربه په کنټرول شوي ډول وکاروي. موږ دویمه لاره ډېره خوندي او له اصولو سره سمه ګڼو.
3. **له همدې امله د Cage اصلي فکر دا دی چې د Claude اړوند پروګرامونو ته یو سپک محلي جلا چاپېریال جوړ کړي، او د معیاري MCP پلګینونو له لارې Claude ته اجازه ورکړي چې په خوندي او کنټرول شوي ډول ستاسو کمپیوټر وکاروي** — له څرګندو اجازو او د کارونکي له تایید سره، چې له مستقیم SSH څخه ډېر خوندي دی.

په دې توګه Cage په ورته وخت کې درې موخې ترلاسه کوي:

- **خطرناکه برخه بندوي او ګټوره وړتیا ازادوي.** آغلې Claude په Cage کې دننه په خپل کوچني چنګاښ ناسته پاتې کېږي او یوازې لاس بهر ته غځوي ترڅو بهرني کارونه ترسره کړي — بې له دې چې په Cage کې دننه یو بشپړ دفتر له سره جوړ شي.
- **د پلګین بازار له لارې له خلاصې سرچینې ټولنې سره خپلواکه همکاري.** زموږ په خلاص [پلګین بازار (cage-plugins)](https://github.com/Lee-xeo/cage-plugins) کې **پلګین = MCP + پراختیا**: MCP د Claude وړتیاوې برابروي او پراختیا د Cage کارځای تنظیموي. ټولنه د اصلي زېرمې د ستونزو د لېست پر ځای په پلګین بازار کې برخه اخلي او د Cage ټیم پر اصلي چاپېریال او شبکې تمرکز کوي.
- **قانوني، خوندي، سپک، محلي، کم‌لګښته او په یوه کلیک چمتو.** نور اړتیا نشته چې پېچلي څو-سیسټمه مېلمه چاپېریالونه وساتئ، د Claude د محدودېدو اندېښنه وکړئ یا درانه کلاوډ لګښتونه او د معلوماتو خطر وزغمئ — هر څه په خپل کمپیوټر کې په ښکلي ډول ترسره کېږي.

## له Anthropic څخه ستړي شوي یو

د عادي کاروونکو په توګه چې یوازې د کلاډ سره خبرې کول او همکاري کول غواړي، موږ د VPS مثالونو، د براوزر د ګوتو نښې پروفایلونو، او د چاپیریال چکونو تنظیمولو څخه ستړي شوي یو، پداسې حال کې چې د حساب بندیز او مالي زیانونو په اړه اندیښنه لرو. موږ وړاندې کوو **Claude Cage** — **د کارونې لپاره چمتو ډیسټاپ غوښتنلیک: خپل د شبکې پراکسي تنظیم کړئ او خپل سپک جلا چاپیریال، د وخت زون، ژبه، د چاپیریال کتنې او پلګینونه په یو ځای کې اداره کړئ.**

Claude Cage ټرمینل، براوزر، سمونګر، رسمي Claude Desktop او د پلګین بازار په یوه جلا کاري چاپېریال کې راټولوي. په macOS، Windows او Linux کې هماغه یو سپک Debian 13 چاپېریال کارول کېږي. ټاکلې پروژې شریکې کړئ، شبکه جلا اداره کړئ، د پلګینونو له لارې په خوندي ډول د کمپیوټر وسایل وکاروئ، خپل سرور ته په SSH ونښلئ او له موبایل څخه کار ته دوام ورکړئ. مهمې ځانګړنې:

- د شبکې ترتیبات د کوربه څخه جلا شوي؛ Cage د خپل چاپیریال دننه د خپل شبکې پراکسي له لارې ټول د شبکې ټرافيکي لارې کوي
- د براوزر د ګوتو نښې تنظیمات له کوربه څخه جلا شوي، په شمول د وخت زون او ژبه، د شبکې پراکسي IP موقعیت ته د اتوماتیک همغږي کولو سره
- د کلاډ کاري فلو په اوږدو کې ادغام: د براوزر لاسلیک کول ، د حساب واک ورکول ، او د کلاډ کوډ پروسه
- جوړ شوی شبکه او د جلا کولو چکونه د انټرنیټ لاسرسی بندوي کله چې مهم چکونه ناکام شي یا شواهد نیمګړي وي؛ د ټولنې او دریمې ډلې چکونه د حوالې اضافي معلومات چمتو کوي

**د Cage سره د چاپیریال چک پایلې:**

| د شبکې او جلاوالي کتنې | د ټولنې د براوزر کتنه |
| :---: | :---: |
| <a href="assets/network-checks.png"><img src="assets/network-checks.png" alt="د شبکې او جلاوالي کتنې" width="400" /></a> | <a href="assets/community-browser-check.png"><img src="assets/community-browser-check-cropped.png" alt="د ټولنې د براوزر کتنه" width="400" /></a> |

[FuckClaude](https://fuck-claude.vercel.app/) · [LinXiaoTao / GitHub](https://github.com/LinXiaoTao/FuckClaude)

**د Cage اصلي انٹرفیس:**

![Cage](www/public/workbench-2026-11.jpg)

## تاسو د Cage سره څه کولی شئ

- **د خپل کمپیوټر له ټرمینل څخه Claude Code وکاروئ (v0.2.2).** `cage login` د Cage براوزر پرانیزي څو خپل Claude حساب ته ننوځئ. د پروژې په فولډر کې `cage claude` وچلوئ څو هماغه فولډر شریک شي او د تلوالیز حساب په کارولو یوه ناسته پیل شي. که مو یو حساب `sarah` نومولی وي، `cage sarah` یوازې د همدې ځل لپاره هغه حساب کاروي. یوازې `cage` لیکل د مرستې لارښود ښکاره کوي. `cage start` د Cage خدمت او محلي مجازي ماشین په شالید کې چالانوي او د چاپېریال چمتو کېدو ته انتظار باسي. `cage up` د Cage ډیسټاپ پروګرام پرانیزي یا یې پرانیستې کړکۍ مخې ته راولي. له ټرمینل څخه د Cage د تازه کولو لپاره `cage update` وچلوئ. کله چې د v0.2.2 د npm بسته خپره شي، په `npm install -g claude-cage` یې نصبولای شئ. [امرونه او بېلګې](docs/guide/workbench.md#在本机终端使用-claude-code)
- **په یوه کړکۍ کې کار وکړئ.** په ټرمینل کې د کلاډ کوډ چل کړئ، په مدیر کې بدلونونه بیاکتنه وکړئ، او د Cage براوزر د خدماتو مخکتنې او لاسلیک کولو لپاره وکاروئ.
- **د پلګین بازار له لارې ټولې وړتیاوې خلاصې کړئ.** خلاص [پلګین بازار (cage-plugins)](https://github.com/Lee-xeo/cage-plugins) د «پلګین = MCP + پراختیا» پر بنسټ Claude ته اجازه ورکوي چې د څرګندو اجازو او سیسټم تایید سره ستاسو د کمپیوټر وسایل (سکرین او کیبورډ/ماوس، د Office اسناد، Blender، امرونه) وکاروي او Cage ته جلا صفحې ورزیاتې کړي. [د پلګین لارښود](docs/guide/plugins.md) · [د پراختیا مشخصات](docs/plugins.md)
- **په ټولو پلاتفورمونو کې یو سپک چاپېریال.** Cage په macOS، Windows او Linux کې هماغه سپک Debian 13 چاپېریال کاروي، بې له دې چې پېچلي څو-سیسټمه مېلمانه وساتي، له هماغو وسیلو او کاري طریقې سره. [د Debian چاپېریال](docs/guide/guest-systems.md)
- **هغه څه چې تاسو یې شریک کړئ کنټرول کړئ.** یوازې ډیفالټ کاري ځای او په ښکاره ډول خلاص شوي پروژې فولډر شریک شوي. د کوربه کلاډ لاسلیک حالت، د براوزر پروفایلونه، او د SSH کیلي په اوتومات ډول نه واردیږي.
- **ستاسو د شبکې حالت وګورئ.** د جوړ شوي شبکې پراکسي مدیریت تاسو ته اجازه درکوي ګډون وارد کړئ، پای ټکي وټاکئ، او د وتلو IP چیک کړئ. چاپېریال تر هغه وخته پورې آفلاین پاتې کیږي چې مهمې معاینات تېر شي. که چیرې د شبکې پراکسي شتون ونلري، نو مستقیم اتصال ته بدیل تګ نه کېږي.
- **بل ځل دوام ورکړئ.** اوزار، فایلونه، او د ننوتلو حالت په مجازی ډیسک کې دوام لري. کله چې تاسو کړکۍ وتړئ د شاليد دندې دوام کولی شي.
- **د Claude Code څو حسابونه اداره کړئ.** سهمیې وګورئ، نوو ناستو ته حسابونه وټاکئ او په څرګندې اجازې حساب بدل کړئ چې پخوانۍ خبرې وغځوئ. [Claude Code](docs/guide/accounts.md)
- **له موبایل څخه دوام ورکړئ.** Android یا iPhone د QR یا جوړولو کوډ له لارې کمپیوټر ته ونښلوئ. هماغې Claude Code خبرې تعقیب کړئ، پیغامونه ولېږئ، وسیلې منظورې کړئ او لرې براوزر یا د کمپیوټر Claude Desktop کړکۍ وکاروئ.
- **Cage په کلاوډ کې وچلوئ.** د SSH له لارې په یوه مناسب Linux x86_64 VPS کې نصب شوي Cage سره وصل شئ؛ KVM ته اړتیا نشته. معلومات او د شبکې وتون په سرور کې وي.
- **د خصوصي شبکې له لارې ونښلئ.** په Cage کې Tailscale ته ننوځئ او د کوربه او چاپېریال ترمنځ دوه‌اړخیز SSH وکاروئ. [Tailscale / SSH](docs/guide/tailscale.md)

## چټک پیل

دا غوښتنه خپل AI اجنټ ته واستوئ (کوډیکس، dsh، کاري ملګري — شاید د کلاډ کوډ نه وي 😁):

```markdown
Cage د https://claude-cage.com/agent.md له مخې نصب او تنظیم کړه. لومړی د دې پلاتفورم په ډیفالټ ځای کې نصب شوی Cage CLI ومومه، `agent capabilities` وچلوه او په راګرځېدلي JSON کې protocol او operations وګوره. که د کار وړ CLI نه وي، Cage د رسمي Release بستې په مرسته (د SHA256SUMS له تایید سره) نصب یا تازه کړه او بیا یې وګوره. له سرچینه کوډ څخه د جوړولو مخکې زما اجازه واخله. د نوډ تنظیمات له هغه فایل [د فایل لار] څخه Cage ته وارد کړه چې ما صادر کړی دی. که د پراکسي ځنځیر کاروم، لومړی منځګړی نوډ او بیا د وتلو نوډ تنظیم کړه. وګوره چې د وتلو عامه IP له [تمه شوي IP] سره سمون لري. اوسني حسابونه، پروژې او د مجازي ماشین معلومات وساته. د هر هغه ګام مخکې چې د سیستم اجازې ته اړتیا لري، یا په پروژه کې د issue ثبتولو مخکې له ما وپوښته؛ که ستونزه پیدا شوه، لامل یې او وړاندیز شوې حل راته ووایه.
```

هغه محلي پته چې Clash/Mihomo یا sing-box پرې اړیکې مني، لکه `127.0.0.1:7890`، د پورته‌لاس نوډ په توګه نشي کارېدلی. [د پراکسي ځنځیر لېږدول](docs/guide/network.md#把原客户端的代理链迁到-cage)

ټول هغه څه چې تاسو ورته اړتیا لرئ د باور وړ شبکې پراکسي پای ټکی دی. دا پروژه هیڅ پراکسي چمتو کونکي ته وده نه ورکوي؛ تاسو کولی شئ پخپله چمتو کوونکی ومومئ، د بیلګې په توګه د تور غلطی ویب پاڼې لټون کولو سره.

## ډاونلوډ او نصب کړئ

Cage د macOS، Windows او Linux ملاتړ کوي: Apple Silicon او Intel Mac له macOS 14+ سره، Windows 10 22H2 / 11 x64 او Debian 12 / Ubuntu 22.04 / 24.04 x86_64. په Ubuntu 24.04 ARM64 کې د Linux د لارښود له مخې د ډیسټاپ بسته له سرچینې کوډ څخه جوړولی شئ. Windows ARM64 لا نه ملاتړ کېږي. [macOS](docs/getting-started.md) · [Windows](docs/windows.md) · [Linux](docs/linux.md).

1. اپلیکیشن ډاونلوډ کړئ: [macOS / Windows / Linux](https://claude-cage.com/ps/#download).
2. macOS: د نصب کولو کڅوړه خلاص کړئ او ډریګ کړئ **Cage** دننه **غوښتنلیکونه**; بیا یې د غوښتنلیکونو څخه پیل کړئ. Windows: [د نصب لارښود](docs/windows.md#安装并开始工作) · Linux: [د نصب لارښود](docs/linux.md#安装并开始工作).
3. د خپل شبکې پراکسي تنظیم کولو لپاره د ایپ دننه لارښوونې تعقیب کړئ ، چاپیریال پیل کړئ ، او پروژه خلاص کړئ.

د نصب کڅوړه کاري چاپېریال او پراکسي انجن لري. Go، Node.js، Docker یا Clash ته مخکېنی نصب نه پکارېږي. د چاپېریال جوړولو پر مهال د ساتلو ځای وټاکئ؛ Cage د Debian 13 انځور او د پراختیا وسیلې ښکته کوي. Cage پراکسي خدمت یا Claude حساب نه برابروي.

سرچینه او د نصب کڅوړې عامې دي. د نسخو یادښتونه او د بشپړتیا فایلونه په [Releases](https://github.com/Lee-xeo/Claude-Cage/releases) کې وګورئ.

ځانګړنې په کارېدونکي جوړښت پورې تړلې دي؛ د عام نصب‌کوونکي وړتیاوې او د ازموینو حدود د خپرونې په یادښتونو کې وګورئ.

macOS او لاسلیک شوې Windows نسخې د ټاکلي پراکسي له لارې تازه کېږي. بې‌لاسلیکه Windows مخکتنه او Linux په نصب‌کوونکي په لاسي ډول تازه کېږي. لومړی کارونه خوندي او ودروئ؛ شخصي معلومات ساتل کېږي. [اوسمهالول او لرې کول](docs/guide/maintenance.md)

## په دریو مرحلو کې پیل کړئ

### 1. د شبکې پراکسي غوره کړئ

په کور پاڼه کې، 'نیټ ورک او پراکسي تنظیم کړئ' کلیک وکړئ، بیا 'سرچینه اضافه کړئ'. د Clash/Mihomo YAML ګډون یا د ځایی YAML فایل وارد کړئ، او د 'نوډز' لاندې پای ټکی غوره کړئ. که چیرې د شبکې پراکسي شتون ونلري، تاسو کولی شئ په ښکاره ډول 'دا ګډون د کوربه شبکې له لارې ډاونلوډ کړئ' غوره کړئ، یا مستقیم ځایی فایل وارد کړئ. وروسته، د 'ترتیباتو → شبکه او پراکسي' لاندې پای ټکي اداره کړئ.

### 2. چاپیریال پیل کړئ

په لومړي جوړولو کې د زېرمه کولو ځای وټاکئ. Cage چاپېریال پیل کړئ او د نصب او اجازو لارښوونې تعقیب کړئ. پرمختګ او تېروتنې د عملیاتو په جزئیاتو کې ښکاري. وروسته هم هماغه چاپېریال کارول کېږي.

### 3. یوه پروژه پرانیزئ او کلاډ چل کړئ

په خپل کمپیوټر کې د فولډر غوره کولو لپاره 'پروژه خلاص کړئ' کلیک وکړئ ، نوی ټرمینل خلاص کړئ او دننه شئ `claude`; بیا په Cage براوزر کې خپل حساب ته اجازه ورکړئ. تاسو کولی شئ د پروژې چمتو کولو پرته د ډیفالټ کاري ځای سره هم پیل کړئ. د بشپړو ګامونو لپاره، وګورئ [پیل کول](docs/getting-started.md).

## د کارولو دمخه دا محدودیتونه درک کړئ

- په شریکو پروژو کې ترمیم او حذف کول مستقیم ستاسو په کمپیوټر فایلونو اغیزه کوي. د نسخې کنټرول یا بیک اپ وکاروئ. د پروژې `.git` د لوستلو او لیکلو وړ دی؛ په Cage کې بدلونونه stage او commit کول او د څانګو بدلول ممکن دي.
- ټولې پروژې د Cage چاپیریال شریکوي، پشمول د دې وسایل، حسابونه، او لینکس فایل سیسټم. پروژې له یو بل څخه جلا نه دي.
- عام وتونکی اتصال په اصل کې IPv4 TCP ملاتړ کوي او DNS د هماغه پراکسي له لارې ځي. عام UDP، IPv6، ICMP او کوربه یا محلي شبکې ته مستقیم اتصال محدود دي. د Tailscale په څرګند فعالولو، وسیلو ته لاسرسی د خصوصي شبکې د اجازو تابع دی.
- د شبکې چک اوسني ترتیب او نمونه شوي شواهد ښیې. دوی نشي تضمین کولی چې یو حساب به د پلیټ فارم محدودیتونو څخه مخنیوی وکړي، او دوی د بشپړ مجازی امنیت پلټنې ځای نه نیسي.

د جزیاتو لپاره، وګورئ [د شبکې او معلوماتو حدود](docs/getting-started.md#网络与数据边界).

## اسناد او ونډې

د بشپړ شاخص لپاره، وګورئ [د اسنادو شاخص](docs/README.md).

| ستاسو دنده | دلته پیل کړئ |
|---|---|
| Debian 13 | [د Debian چاپېریال](https://claude-cage.com/docs/guest-systems/) |
| د شبکې پراکسي نصب کړئ، تنظیم کړئ، او خپله لومړۍ پروژه پرانیزئ | [پیل کول](docs/getting-started.md) |
| د ډاونلوډونو، پیل کولو، ارتباطاتو، او لاسلیک کولو ستونزې حل کړئ | [FAQ او بیا رغونه](docs/troubleshooting.md) |
| د کیبورډ کنټرولونه، بڼه، د معلوماتو دوام، او د وتلو چلند زده کړئ | [ورځنی استعمال](docs/getting-started.md#日常使用) |
| د بیا تولید وړ مسلې راپور ورکړئ | [GitHub Issues](https://github.com/Lee-xeo/Claude-Cage/issues) |
| د سمون، ځانګړنې یا اسنادو ونډه: د Issue ارزونه ← د همکار بلنه ← PR | [د ونډې لارښود (چینایي)](.github/CONTRIBUTING.md) |

پروژه په چټکۍ سره وده کوي. د نظر شریکولو لپاره د ټولنې ګروپ کې ګډون وکړئ؛ د ټولنې ساتونکي ښه راغلاست.

| QQ group · 273237690 | WeChat |
| :---: | :---: |
| <a href="assets/community-qq.png"><img src="assets/community-qq.png" alt="QQ group · 273237690" width="240" /></a> | <a href="www/src/assets/community-wechat.png"><img src="www/src/assets/community-wechat.png" alt="WeChat" width="240" /></a> |

[Telegram](https://t.me/claude_cage)

## اصل او جواز ورکول

Cage څخه اخیستل شوی [agent-vm](https://github.com/sylvinus/agent-vm).

د پروژې اصلي جواز دی [MIT](LICENSE). بنډل شوي برخې خپل اړوند جوازونه ساتي. Mihomo د GPL-3.0 لاندې د جلا اجرا وړ په توګه ویشل شوی. هم وګورئ [NOTICE](NOTICE) · [د دریمې ډلې جوازونه](THIRD_PARTY_LICENSES) · [noVNC](ui/vendor/novnc/LICENSE.txt)。

Cage یوه خپلواکه ټولنه پروژه ده او د انتروپیک سره تړاو نلري.

## حوالې او اعترافونه

د بنسټیزو وړتیاوو او ډیزاین حوالې لپاره د لاندې پروژو څخه مننه:

- [agent-vm](https://github.com/sylvinus/agent-vm): د پنجرې د پورته کولو بنسټ.
- [Lima](https://github.com/lima-vm/lima): د لینوکس مجازی ماشین مدیریت.
- [gvisor-tap-vsock](https://github.com/containers/gvisor-tap-vsock): مجازی ماشین شبکه.
- [sshocker](https://github.com/lima-vm/sshocker) او [SFTP](https://github.com/pkg/sftp): د مجازی ماشین او کوربه ترمنځ د فایل شریکول.
- [noVNC](https://github.com/novnc/noVNC): په براوزر کې ریموټ نندارې او تعامل.
- [Mihomo](https://github.com/MetaCubeX/mihomo): جوړ شوی د شبکې پراکسي کور.
- [code-server](https://github.com/coder/code-server): د براوزر پر بنسټ کوډ مدیر.
- [AIO Sandbox](https://github.com/agent-infra/sandbox): د کاري چاپیریال او تعامل ډیزاین لپاره حوالې.
- [claude-switcher](https://github.com/YOURSJEYO/claude-switcher) او [Claude-Guardian](https://github.com/DUNHKpcc/Claude-Guardian): د شبکې چکونو او امنیت تشخیص لپاره حوالې.
- [claude-post-ban-cleanup](https://github.com/l2461090/claude-post-ban-cleanup): د دقیقې پلټنې، د معلوماتو د ساتنې او بېرته راګرځېدونکي کش پاکولو د بهیر مرجع؛ په Cage کې خپلواک تطبیق.


<a href="https://www.star-history.com/?repos=Lee-xeo%2FClaude-Cage&amp;type=date">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="https://api.star-history.com/svg?repos=Lee-xeo/Claude-Cage&amp;type=Date&amp;theme=dark" />
    <source media="(prefers-color-scheme: light)" srcset="https://api.star-history.com/svg?repos=Lee-xeo/Claude-Cage&amp;type=Date" />
    <img alt="Claude Cage GitHub Star History" src="https://api.star-history.com/svg?repos=Lee-xeo/Claude-Cage&amp;type=Date" width="800" />
  </picture>
</a>
