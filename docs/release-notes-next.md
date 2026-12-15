# Release notes draft — double-click startup
- شغّل ملف ويندوز بضغطتين، من غير سكربت تشغيل ولا إعدادات: بيفتح المتصفح لوحده على http://localhost:8080 (ولو المنفذ مشغول بيختار اللي بعده ويطبع الرابط).
- أول تشغيل: كلمة أول دخول بتظهر في النافذة وبتتحفظ في data/first-login.txt — ادخل بمعرف المطبعة system واسم admin وغيّر الكلمة، وبعدين امسح الملف.
- التشغيل المحلي آمن افتراضيًا (127.0.0.1 بس). لخدمة شبكة: HOST=0.0.0.0.
- Double-click the Windows binary — no start script, no env vars. Browser opens automatically; first-login password is in the console window and data/first-login.txt (slug system, user admin, forced change).
