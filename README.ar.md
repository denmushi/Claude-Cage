<div align="center">

<h1>Claude Cage</h1>

**احتفظ بالآنسة كلود في قفص، حتى نتمكن من حماية وقتنا معًا بشكل أفضل**

<img src="assets/claude-cage-character.png" alt="Claude Cage" width="320" />

[![Release](https://img.shields.io/github/v/release/Lee-xeo/Claude-Cage?include_prereleases)](https://github.com/Lee-xeo/Claude-Cage/releases) [![MIT](https://img.shields.io/badge/license-MIT-blue)](LICENSE)

<a href="https://trendshift.io/repositories/339051#achievements"><img src="https://trendshift.io/api/badge/trendshift/repositories/339051/daily?language=Go" alt="Trendshift — Go Repository of the Day" width="250" height="55" /></a> <a href="https://trendshift.io/repositories/339051#achievements"><img src="https://trendshift.io/api/badge/trendshift/repositories/339051/weekly?language=Go" alt="Trendshift — Go Repository of the Week" width="250" height="55" /></a>

<a href="https://trendshift.io/repositories/339051#achievements"><img src="https://trendshift.io/api/badge/trendshift/repositories/339051/daily" alt="Trendshift — Repository of the Day" width="250" height="55" /></a> <a href="https://trendshift.io/repositories/339051#achievements"><img src="https://trendshift.io/api/badge/trendshift/repositories/339051/weekly" alt="Trendshift — Repository of the Week" width="250" height="55" /></a>

**[موقع المشروع](https://claude-cage.com/) · [تنزيل التطبيق](https://claude-cage.com/ar/#download) · [البدء](docs/getting-started.md) · [الأسئلة الشائعة](docs/troubleshooting.md) · [دليل الاستخدام (بالصينية)](https://claude-cage.com/docs/)**

[简体中文](README.md) · [繁體中文](README.zh-TW.md) · [Русский](README.ru.md) · [العربية](README.ar.md) · [فارسی](README.fa.md) · [한국어](README.ko.md) · [Español](README.es.md) · [မြန်မာဘာသာ](README.my.md) · [Беларуская](README.be.md) · [پښتو](README.ps.md) · [دری](README.prs.md) · [አማርኛ](README.am.md) · [Soomaali](README.so.md) · [ትግርኛ](README.ti.md) · [Français](README.fr.md)

</div>

## فلسفة التصميم

1. **Claude نفسه آمن، لكن غلاف التشغيل (harness) والبرامج المرتبطة به ليست كذلك** — بما في ذلك Claude Code وClaude Desktop ورسائل البريد الإلكتروني والصفحات وإشارات البيئة التي تصل إلى المتصفح.
2. **للاستفادة من قدرات Claude بأمان، يوجد عادةً مساران: الوكيل العكسي أو التحكم عن بُعد** — إما إخراج Claude من خادم لتشغيله مباشرةً على الجهاز المضيف، أو نشره في بيئة معزولة يتحكم منها بالمضيف بشكل مضبوط. ونرى أن المسار الثاني أكثر أمانًا وامتثالًا.
3. **لذلك تقوم فكرة Cage الأساسية على بناء بيئة محلية خفيفة ومعزولة لبرامج Claude، ثم تمكين Claude عبر إضافات MCP القياسية من استخدام قدرات جهازك بأمان وتحت سيطرتك** — مع تصريح واضح بالصلاحيات وموافقة المستخدم لكل عملية، وهو أكثر أمانًا من فتح SSH مباشر.

وبذلك يحقق Cage ثلاثة أهداف في آنٍ واحد:

- **عزل ما هو خطير، وإتاحة ما هو مفيد.** تبقى الآنسة Claude مطمئنة داخل Cage جالسةً على سلطعونها الصغير، وتمد يدها لإنجاز العمل في الخارج دون الحاجة إلى إعادة بناء مكتب كامل داخل القفص.
- **تعاون مفصول مع مجتمع المصادر المفتوحة عبر سوق الإضافات.** في [سوق الإضافات المفتوح (cage-plugins)](https://github.com/Lee-xeo/cage-plugins)، **الإضافة = MCP + امتداد**: يوفّر MCP القدرات لـ Claude، ويخصّص الامتداد واجهة Cage. يساهم المجتمع بالأدوات واللوحات في سوق الإضافات بدلًا من تكديسها في قضايا المستودع الرئيسي، بينما يركز فريق Cage على البيئة والعزل والشبكة.
- **امتثال وأمان وخفة ومحلية وتكلفة منخفضة، مع تثبيت وإعداد بنقرة واحدة.** لا حاجة بعد الآن لصيانة أنظمة ضيفة متعددة ومعقدة، ولا قلق من تقييد قدرات Claude أو التكاليف السحابية المرتفعة أو أمان البيانات — كل شيء يعمل بأناقة على جهازك.

## ضقنا ذرعًا بـ Anthropic

باعتبارنا مستخدمين عاديين يريدون فقط التحدث والتعاون مع Claude، فقد سئمنا تكوين مثيلات VPS وملفات تعريف بصمات المتصفح والتحقق من البيئة، بينما نشعر بالقلق بشأن حظر الحسابات والخسائر المالية. نحن نقدم **Claude Cage** — **تطبيق سطح مكتب جاهز للاستخدام: قم بتكوين وكيل الشبكة الخاص بك وإدارة البيئة المعزولة الخفيفة والمنطقة الزمنية واللغة وفحوصات البيئة والإضافات في مكان واحد.**

يجمع Claude Cage الطرفية والمتصفح والمحرر وتطبيق Claude Desktop الرسمي وسوق الإضافات في مساحة عمل واحدة معزولة. على macOS وWindows وLinux يستخدم البيئة الخفيفة نفسها: Debian 13. شارك المشاريع التي تختارها، وأدر الشبكة بشكل مستقل، واستخدم أدوات جهازك بأمان عبر الإضافات، واتصل بخادمك عبر SSH، وتابع مهامك من الهاتف. أبرز الميزات:

- إعدادات الشبكة معزولة عن المضيف؛ يقوم Cage بتوجيه كل حركة مرور الشبكة داخل بيئته من خلال وكيل الشبكة الخاص به
- إعدادات بصمة المتصفح معزولة عن المضيف، بما في ذلك المنطقة الزمنية واللغة، مع مزامنة تلقائية لموقع IP الخاص بوكيل الشبكة
- التكامل خلال سير عمل Claude: تسجيل الدخول في المتصفح، وتخويل الحساب، وعملية Claude Code
- تعمل فحوصات الشبكة والعزل المضمنة على إيقاف الوصول إلى الإنترنت عند فشل عمليات التحقق المهمة أو عدم اكتمال الأدلة؛ توفر فحوصات المجتمع والأطراف الثالثة معلومات مرجعية إضافية

**نتائج فحص البيئة باستخدام Cage:**

| فحص الشبكة والعزل | فحص المتصفح من المجتمع |
| :---: | :---: |
| <a href="assets/network-checks.png"><img src="assets/network-checks.png" alt="فحص الشبكة والعزل" width="400" /></a> | <a href="assets/community-browser-check.png"><img src="assets/community-browser-check-cropped.png" alt="فحص المتصفح من المجتمع" width="400" /></a> |

[FuckClaude](https://fuck-claude.vercel.app/) · [LinXiaoTao / GitHub](https://github.com/LinXiaoTao/FuckClaude)

**الواجهة الرئيسية للقفص:**

![Cage](www/public/workbench-2026-11.jpg)

## ما يمكنك فعله مع كيج

- **استخدم Claude Code من طرفية جهازك (v0.2.2).** يفتح `cage login` متصفح Cage لتسجيل الدخول إلى حساب Claude. شغّل `cage claude` داخل مجلد المشروع لمشاركته وبدء جلسة بالحساب الافتراضي. إذا سمّيت حسابًا `sarah`، فاستخدم `cage sarah` لاختياره لهذا التشغيل فقط. يعرض الأمر `cage` وحده المساعدة. يشغّل `cage start` خدمة Cage والجهاز الظاهري المحلي في الخلفية وينتظر حتى تصبح البيئة جاهزة. يفتح `cage up` تطبيق سطح المكتب أو يُظهر نافذته المفتوحة في المقدمة. لتحديث Cage من الطرفية، شغّل `cage update`. بعد نشر حزمة npm للإصدار v0.2.2، يمكنك تثبيتها بالأمر `npm install -g claude-cage`. [الأوامر والأمثلة](docs/guide/workbench.md#在本机终端使用-claude-code)
- **العمل في نافذة واحدة.** قم بتشغيل Claude Code في الجهاز، وراجع التغييرات في المحرر، واستخدم متصفح Cage لمعاينة الخدمات وتسجيل الدخول.
- **أطلق جميع القدرات عبر سوق الإضافات.** يضم [سوق الإضافات المفتوح (cage-plugins)](https://github.com/Lee-xeo/cage-plugins) مبدأ «الإضافة = MCP + امتداد»: يتيح لـ Claude استخدام أدوات جهازك بأمان وتحت إشرافك (التحكم بالشاشة ولوحة المفاتيح والفأرة، ومستندات Office، وBlender، والأوامر المحلية) وإضافة صفحات معزولة لتخصيص Cage مع صلاحيات معلنة وتأكيد النظام. [دليل الإضافات](docs/guide/plugins.md) · [مواصفات التطوير](docs/plugins.md)
- **بيئة خفيفة واحدة على جميع المنصات.** يستخدم Cage بيئة Debian 13 الخفيفة نفسها على macOS وWindows وLinux دون الحاجة لصيانة أنظمة ضيفة متعددة، بالأدوات نفسها وطريقة العمل نفسها. [بيئة Debian](docs/guide/guest-systems.md)
- **السيطرة على ما تشاركه.** تتم مشاركة مساحة العمل الافتراضية ومجلدات المشروع المفتوحة بشكل صريح فقط. لا يتم استيراد حالة تسجيل دخول Claude للمضيف وملفات تعريف المتصفح ومفاتيح SSH تلقائيًا.
- **انظر حالة الشبكة الخاصة بك.** تتيح لك إدارة وكيل الشبكة المضمنة استيراد الاشتراكات وتحديد نقاط النهاية والتحقق من عنوان IP الخاص بالخروج. تظل البيئة غير متصلة بالإنترنت حتى تمر عمليات التحقق المهمة. إذا كان وكيل الشبكة غير متوفر، فلا يمكن الرجوع إلى الاتصال المباشر.
- **استمر في المرة القادمة.** تستمر الأدوات والملفات وحالة تسجيل الدخول على القرص الظاهري. يمكن أن تستمر مهام الخلفية في العمل عند إغلاق النافذة.
- **إدارة عدة حسابات Claude Code.** اعرض الحصص وخصص الحسابات للجلسات الجديدة، وبدّل الحساب لمتابعة السجل بعد الحصول على إذن صريح. [Claude Code](docs/guide/accounts.md)
- **تابع من هاتفك.** اربط Android أو iPhone بالكمبيوتر باستخدام رمز QR أو رمز الاقتران. تابع محادثات Claude Code نفسها، وأرسل الرسائل ووافق على الأدوات، واستخدم المتصفح البعيد أو نافذة Claude Desktop على الكمبيوتر.
- **تشغيل Cage في السحابة.** اتصل عبر SSH ببيئة Cage المنشورة على VPS متوافق يعمل بنظام Linux x86_64، دون الحاجة إلى KVM. تبقى البيانات ومخرج الشبكة على الخادم.
- **اتصل عبر شبكة خاصة.** سجّل الدخول إلى Tailscale داخل Cage للاتصال عبر SSH بين المضيف والبيئة في الاتجاهين. [Tailscale / SSH](docs/guide/tailscale.md)

## بداية سريعة

أرسل هذا الطلب إلى وكيل الذكاء الاصطناعي لديك (codex، dsh، Workbuddy - ربما ليس Claude Code 😁):

```markdown
ثبّت Cage واضبطه باتباع https://claude-cage.com/agent.md. ابحث أولًا عن Cage CLI مثبّت مسبقًا في الموقع الافتراضي لهذه المنصة، وشغّل `agent capabilities` وتحقّق من protocol وoperations في JSON المُعاد. إذا لم يوجد CLI صالح للاستخدام، فثبّت Cage أو حدّثه بحزمة Release رسمية (مع التحقق من SHA256SUMS) ثم أعد الفحص. اطلب موافقتي قبل البناء من الشفرة المصدرية. استورد إلى Cage إعدادات العقدة التي صدّرتها إلى [مسار الملف]. إذا كنت أستخدم سلسلة وكلاء فاضبط عقدة الترحيل ثم عقدة الخروج. تحقّق من أن عنوان IP العام عند الخروج يطابق [العنوان المتوقع]. احتفظ بالحسابات والمشاريع وبيانات الجهاز الافتراضي الموجودة. اسألني قبل أي خطوة تتطلب تفويضًا من النظام أو قبل تقديم issue للمشروع، وعند حدوث مشكلة أخبرني بسببها وبالحل المقترح.
```

لا يمكن استخدام عنوان الاستماع المحلي لـ Clash/Mihomo أو sing-box، مثل `127.0.0.1:7890`، عنوانًا لعقدة المنبع. [نقل سلسلة الوكلاء](docs/guide/network.md#把原客户端的代理链迁到-cage)

كل ما تحتاجه هو نقطة نهاية وكيل شبكة موثوقة. لا يروج هذا المشروع لأي مزود وكيل؛ يمكنك العثور على مقدم الخدمة بنفسك، على سبيل المثال من خلال البحث عن موقع Black Error على الويب.

## التنزيل والتثبيت

يدعم Cage أنظمة macOS وWindows وLinux: أجهزة Apple Silicon وIntel Mac مع macOS 14+، وWindows 10 22H2 / 11 x64، وDebian 12 / Ubuntu 22.04 / 24.04 x86_64. يمكن بناء حزمة سطح المكتب من المصدر على Ubuntu 24.04 ARM64 باتباع دليل Linux. لا يُدعم Windows ARM64 حاليًا. [macOS](docs/getting-started.md) · [Windows](docs/windows.md) · [Linux](docs/linux.md).

1. تنزيل التطبيق: [macOS / Windows / Linux](https://claude-cage.com/ar/#download).
2. macOS: افتح حزمة التثبيت واسحب **Cage** في **التطبيقات**; ثم قم بتشغيله من التطبيقات. Windows: [دليل التثبيت](docs/windows.md#安装并开始工作) · Linux: [دليل التثبيت](docs/linux.md#安装并开始工作).
3. اتبع الإرشادات الموجودة في التطبيق لتكوين وكيل الشبكة الخاص بك، وبدء تشغيل البيئة، وفتح المشروع.

تتضمن حزمة التثبيت مساحة العمل ومحرك الوكيل. لا تحتاج إلى تثبيت Go أو Node.js أو Docker أو Clash مسبقًا. عند إنشاء البيئة اختر مكان التخزين، وسينزّل Cage صورة Debian 13 وأدوات التطوير. لا يوفر Cage خدمة وكيل أو حساب Claude.

الكود المصدري وحزم التثبيت متاحة للعامة. تجد ملاحظات الإصدارات وملفات التحقق في [Releases](https://github.com/Lee-xeo/Claude-Cage/releases).

تعتمد الميزات على البناء المستخدم؛ راجع ملاحظات الإصدار لقدرات المثبّت العام ونطاق التحقق منه.

تُحدَّث macOS وإصدارات Windows الموقعة عبر الوكيل المحدد. تُحدَّث معاينة Windows غير الموقعة وLinux يدويًا باستخدام المثبّت. احفظ المهام وأوقفها قبل التحديث؛ تبقى البيانات الشخصية محفوظة. [التحديث وإلغاء التثبيت](docs/guide/maintenance.md)

## ابدأ في ثلاث خطوات

### 1. حدد وكيل الشبكة

في الصفحة الرئيسية، انقر فوق "تكوين الشبكة والوكيل"، ثم "إضافة مصدر". قم باستيراد اشتراك Clash/Mihomo YAML أو ملف YAML محلي، وحدد نقطة نهاية ضمن "العقد". في حالة عدم توفر وكيل شبكة، يمكنك تحديد "تنزيل هذا الاشتراك من خلال الشبكة المضيفة" بشكل صريح، أو استيراد ملف محلي مباشرةً. لاحقًا، قم بإدارة نقاط النهاية ضمن "الإعدادات → الشبكة والوكيل".

### 2. ابدأ البيئة

عند الإنشاء الأول، اختر موقع التخزين. شغّل بيئة Cage واتبع خطوات التثبيت والأذونات. يعرض قسم تفاصيل العملية التقدم والأخطاء. تستخدم عمليات التشغيل التالية البيئة نفسها.

### 3. افتح مشروعًا وقم بتشغيل كلود

انقر فوق "فتح المشروع" لتحديد مجلد على جهاز الكمبيوتر الخاص بك، وافتح محطة جديدة، ثم أدخل `claude`; ثم قم بتفويض حسابك الخاص في متصفح Cage. يمكنك أيضًا البدء بمساحة العمل الافتراضية دون إعداد مشروع. للحصول على الخطوات الكاملة، راجع [البدء](docs/getting-started.md).

## افهم هذه الحدود قبل الاستخدام

- تؤثر عمليات التحرير والحذف في المشاريع المشتركة بشكل مباشر على الملفات الموجودة على جهاز الكمبيوتر الخاص بك. استخدم التحكم في الإصدار أو النسخ الاحتياطية. دليل `.git` في المشروع قابل للقراءة والكتابة، ويمكن تجهيز التغييرات وإنشاء الالتزامات وتبديل الفروع داخل Cage.
- تشترك جميع المشاريع في بيئة Cage واحدة، بما في ذلك أدواتها وحساباتها ونظام ملفات Debian. المشاريع ليست معزولة عن بعضها البعض.
- يدعم الاتصال العام الصادر افتراضيًا IPv4 TCP ويمر DNS عبر الوكيل نفسه. تُقيَّد UDP وIPv6 وICMP العامة والاتصالات المباشرة بالمضيف والشبكة المحلية. عند تفعيل Tailscale صراحةً، يخضع الوصول إلى الأجهزة لأذونات الشبكة الخاصة.
- تُظهر عمليات فحص الشبكة التكوين الحالي والأدلة التي تم أخذ عينات منها. ولا يمكنها ضمان أن الحساب سوف يتجنب قيود النظام الأساسي، ولا تحل محل تدقيق أمان المحاكاة الافتراضية الكامل.

لمزيد من التفاصيل، انظر [حدود الشبكة والبيانات](docs/getting-started.md#网络与数据边界).

## التوثيق والمساهمات

للحصول على الفهرس الكامل، انظر [فهرس التوثيق](docs/README.md).

| مهمتك | ابدأ هنا |
|---|---|
| Debian 13 | [بيئة Debian](https://claude-cage.com/docs/guest-systems/) |
| قم بتثبيت وكيل الشبكة وتكوينه وافتح مشروعك الأول | [البدء](docs/getting-started.md) |
| استكشاف أخطاء التنزيلات وبدء التشغيل والاتصال وتسجيل الدخول وإصلاحها | [الأسئلة الشائعة والاسترداد](docs/troubleshooting.md) |
| تعرف على عناصر التحكم في لوحة المفاتيح والمظهر واستمرارية البيانات وسلوك الخروج | [الاستخدام اليومي](docs/getting-started.md#日常使用) |
| الإبلاغ عن مشكلة قابلة للتكرار | [GitHub Issues](https://github.com/Lee-xeo/Claude-Cage/issues) |
| المساهمة بإصلاح أو ميزة أو توثيق: مراجعة Issue ← دعوة متعاون ← PR | [دليل المساهمة (بالصينية)](.github/CONTRIBUTING.md) |

المشروع يتطور بسرعة. انضم إلى مجموعة المجتمع لمشاركة التعليقات؛ مشرفو المجتمع مرحب بهم.

| QQ group · 273237690 | WeChat |
| :---: | :---: |
| <a href="assets/community-qq.png"><img src="assets/community-qq.png" alt="QQ group · 273237690" width="240" /></a> | <a href="www/src/assets/community-wechat.png"><img src="www/src/assets/community-wechat.png" alt="WeChat" width="240" /></a> |

[Telegram](https://t.me/claude_cage)

## الأصول والترخيص

القفص مشتق من [agent-vm](https://github.com/sylvinus/agent-vm).

الترخيص الرئيسي للمشروع هو [MIT](LICENSE). تحتفظ المكونات المجمعة بالتراخيص الخاصة بها. يتم توزيع Mihomo كملف قابل للتنفيذ منفصل تحت GPL-3.0. انظر أيضا [NOTICE](NOTICE) · [تراخيص الطرف الثالث](THIRD_PARTY_LICENSES) · [noVNC](ui/vendor/novnc/LICENSE.txt)。

Cage هو مشروع مجتمعي مستقل ولا ينتمي إلى Anthropic.

## المراجع والاعترافات

بفضل المشاريع التالية للقدرات التأسيسية ومراجع التصميم:

- [agent-vm](https://github.com/sylvinus/agent-vm): الأساس المنبع للقفص.
- [Lima](https://github.com/lima-vm/lima): إدارة الجهاز الظاهري لينكس.
- [gvisor-tap-vsock](https://github.com/containers/gvisor-tap-vsock): شبكات الآلة الافتراضية.
- [sshocker](https://github.com/lima-vm/sshocker) و [SFTP](https://github.com/pkg/sftp): مشاركة الملفات بين الجهاز الظاهري والمضيف.
- [noVNC](https://github.com/novnc/noVNC): العرض عن بعد والتفاعل في المتصفح.
- [Mihomo](https://github.com/MetaCubeX/mihomo): جوهر وكيل الشبكة المدمج.
- [code-server](https://github.com/coder/code-server): محرر التعليمات البرمجية القائم على المتصفح.
- [AIO Sandbox](https://github.com/agent-infra/sandbox): مراجع لبيئة العمل وتصميم التفاعل.
- [claude-switcher](https://github.com/YOURSJEYO/claude-switcher) و [Claude-Guardian](https://github.com/DUNHKpcc/Claude-Guardian): مراجع لفحوصات الشبكة والتشخيص الأمني.
- [claude-post-ban-cleanup](https://github.com/l2461090/claude-post-ban-cleanup): مرجع لجرد البيانات وحمايتها وتنظيف الذاكرة المؤقتة مع إمكانية الاستعادة؛ تنفيذ مستقل في Cage.


<a href="https://www.star-history.com/?repos=Lee-xeo%2FClaude-Cage&amp;type=date">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="https://api.star-history.com/svg?repos=Lee-xeo/Claude-Cage&amp;type=Date&amp;theme=dark" />
    <source media="(prefers-color-scheme: light)" srcset="https://api.star-history.com/svg?repos=Lee-xeo/Claude-Cage&amp;type=Date" />
    <img alt="Claude Cage GitHub Star History" src="https://api.star-history.com/svg?repos=Lee-xeo/Claude-Cage&amp;type=Date" width="800" />
  </picture>
</a>
