// SPDX-License-Identifier: MIT

// Structural Quran metadata tables derived from Tanzil Project metadata
// (https://tanzil.net, Creative Commons Attribution 3.0): 114 Surahs, 6,236 Ayahs,
// 30 Juz, 604 Madani Mushaf pages, and all 15 classical Hafs Sajdahs (including 22:77).
package quran

const (
	TotalSurahs      = 114
	TotalAyahs       = 6236
	TotalJuz         = 30
	TotalMadaniPages = 604
	TotalSajdahs     = 15
)

// SurahMeta holds canonical structural metadata for a Surah (1..114).
type SurahMeta struct {
	Number          int    `json:"surah"`
	NameAR          string `json:"name_ar"`
	NameTranslit    string `json:"name_translit"`
	NameEN          string `json:"name_en"`
	AyahCount       int    `json:"ayah_count"`
	StartGlobalAyah int    `json:"start_global_ayah"`
	RevelationPlace string `json:"revelation_place"`
	RevelationOrder int    `json:"revelation_order"`
	RukuCount       int    `json:"ruku_count"`
	BismillahPre    bool   `json:"bismillah_pre"`
	StartPage       int    `json:"start_page"`
	EndPage         int    `json:"end_page"`
}

// AyahCoord represents a canonical (surah, ayah) boundary coordinate.
type AyahCoord struct {
	Surah uint16
	Ayah  uint16
}

// SajdahMeta holds canonical metadata for one of the 15 Quranic prostration verses.
type SajdahMeta struct {
	Number int    `json:"sajdah_number"`
	Surah  int    `json:"surah"`
	Ayah   int    `json:"ayah"`
	Type   string `json:"type"`
}

var canonicalSurahs = [TotalSurahs]SurahMeta{
	{Number: 1, NameAR: "الفاتحة", NameTranslit: "Al-Faatiha", NameEN: "The Opening", AyahCount: 7, StartGlobalAyah: 1, RevelationPlace: "Makki", RevelationOrder: 5, RukuCount: 1, BismillahPre: false, StartPage: 1, EndPage: 1},
	{Number: 2, NameAR: "البقرة", NameTranslit: "Al-Baqara", NameEN: "The Cow", AyahCount: 286, StartGlobalAyah: 8, RevelationPlace: "Madani", RevelationOrder: 87, RukuCount: 40, BismillahPre: true, StartPage: 2, EndPage: 49},
	{Number: 3, NameAR: "آل عمران", NameTranslit: "Aal-i-Imraan", NameEN: "The Family of Imraan", AyahCount: 200, StartGlobalAyah: 294, RevelationPlace: "Madani", RevelationOrder: 89, RukuCount: 20, BismillahPre: true, StartPage: 50, EndPage: 76},
	{Number: 4, NameAR: "النساء", NameTranslit: "An-Nisaa", NameEN: "The Women", AyahCount: 176, StartGlobalAyah: 494, RevelationPlace: "Madani", RevelationOrder: 92, RukuCount: 24, BismillahPre: true, StartPage: 77, EndPage: 106},
	{Number: 5, NameAR: "المائدة", NameTranslit: "Al-Maaida", NameEN: "The Table", AyahCount: 120, StartGlobalAyah: 670, RevelationPlace: "Madani", RevelationOrder: 112, RukuCount: 16, BismillahPre: true, StartPage: 106, EndPage: 127},
	{Number: 6, NameAR: "الأنعام", NameTranslit: "Al-An'aam", NameEN: "The Cattle", AyahCount: 165, StartGlobalAyah: 790, RevelationPlace: "Makki", RevelationOrder: 55, RukuCount: 20, BismillahPre: true, StartPage: 128, EndPage: 150},
	{Number: 7, NameAR: "الأعراف", NameTranslit: "Al-A'raaf", NameEN: "The Heights", AyahCount: 206, StartGlobalAyah: 955, RevelationPlace: "Makki", RevelationOrder: 39, RukuCount: 24, BismillahPre: true, StartPage: 151, EndPage: 176},
	{Number: 8, NameAR: "الأنفال", NameTranslit: "Al-Anfaal", NameEN: "The Spoils of War", AyahCount: 75, StartGlobalAyah: 1161, RevelationPlace: "Madani", RevelationOrder: 88, RukuCount: 10, BismillahPre: true, StartPage: 177, EndPage: 186},
	{Number: 9, NameAR: "التوبة", NameTranslit: "At-Tawba", NameEN: "The Repentance", AyahCount: 129, StartGlobalAyah: 1236, RevelationPlace: "Madani", RevelationOrder: 113, RukuCount: 16, BismillahPre: false, StartPage: 187, EndPage: 207},
	{Number: 10, NameAR: "يونس", NameTranslit: "Yunus", NameEN: "Jonas", AyahCount: 109, StartGlobalAyah: 1365, RevelationPlace: "Makki", RevelationOrder: 51, RukuCount: 11, BismillahPre: true, StartPage: 208, EndPage: 221},
	{Number: 11, NameAR: "هود", NameTranslit: "Hud", NameEN: "Hud", AyahCount: 123, StartGlobalAyah: 1474, RevelationPlace: "Makki", RevelationOrder: 52, RukuCount: 10, BismillahPre: true, StartPage: 221, EndPage: 235},
	{Number: 12, NameAR: "يوسف", NameTranslit: "Yusuf", NameEN: "Joseph", AyahCount: 111, StartGlobalAyah: 1597, RevelationPlace: "Makki", RevelationOrder: 53, RukuCount: 12, BismillahPre: true, StartPage: 235, EndPage: 248},
	{Number: 13, NameAR: "الرعد", NameTranslit: "Ar-Ra'd", NameEN: "The Thunder", AyahCount: 43, StartGlobalAyah: 1708, RevelationPlace: "Madani", RevelationOrder: 96, RukuCount: 6, BismillahPre: true, StartPage: 249, EndPage: 255},
	{Number: 14, NameAR: "ابراهيم", NameTranslit: "Ibrahim", NameEN: "Abraham", AyahCount: 52, StartGlobalAyah: 1751, RevelationPlace: "Makki", RevelationOrder: 72, RukuCount: 7, BismillahPre: true, StartPage: 255, EndPage: 261},
	{Number: 15, NameAR: "الحجر", NameTranslit: "Al-Hijr", NameEN: "The Rock", AyahCount: 99, StartGlobalAyah: 1803, RevelationPlace: "Makki", RevelationOrder: 54, RukuCount: 6, BismillahPre: true, StartPage: 262, EndPage: 267},
	{Number: 16, NameAR: "النحل", NameTranslit: "An-Nahl", NameEN: "The Bee", AyahCount: 128, StartGlobalAyah: 1902, RevelationPlace: "Makki", RevelationOrder: 70, RukuCount: 16, BismillahPre: true, StartPage: 267, EndPage: 281},
	{Number: 17, NameAR: "الإسراء", NameTranslit: "Al-Israa", NameEN: "The Night Journey", AyahCount: 111, StartGlobalAyah: 2030, RevelationPlace: "Makki", RevelationOrder: 50, RukuCount: 12, BismillahPre: true, StartPage: 282, EndPage: 293},
	{Number: 18, NameAR: "الكهف", NameTranslit: "Al-Kahf", NameEN: "The Cave", AyahCount: 110, StartGlobalAyah: 2141, RevelationPlace: "Makki", RevelationOrder: 69, RukuCount: 12, BismillahPre: true, StartPage: 293, EndPage: 304},
	{Number: 19, NameAR: "مريم", NameTranslit: "Maryam", NameEN: "Mary", AyahCount: 98, StartGlobalAyah: 2251, RevelationPlace: "Makki", RevelationOrder: 44, RukuCount: 6, BismillahPre: true, StartPage: 305, EndPage: 312},
	{Number: 20, NameAR: "طه", NameTranslit: "Taa-Haa", NameEN: "Taa-Haa", AyahCount: 135, StartGlobalAyah: 2349, RevelationPlace: "Makki", RevelationOrder: 45, RukuCount: 8, BismillahPre: true, StartPage: 312, EndPage: 321},
	{Number: 21, NameAR: "الأنبياء", NameTranslit: "Al-Anbiyaa", NameEN: "The Prophets", AyahCount: 112, StartGlobalAyah: 2484, RevelationPlace: "Makki", RevelationOrder: 73, RukuCount: 7, BismillahPre: true, StartPage: 322, EndPage: 331},
	{Number: 22, NameAR: "الحج", NameTranslit: "Al-Hajj", NameEN: "The Pilgrimage", AyahCount: 78, StartGlobalAyah: 2596, RevelationPlace: "Madani", RevelationOrder: 103, RukuCount: 10, BismillahPre: true, StartPage: 332, EndPage: 341},
	{Number: 23, NameAR: "المؤمنون", NameTranslit: "Al-Muminoon", NameEN: "The Believers", AyahCount: 118, StartGlobalAyah: 2674, RevelationPlace: "Makki", RevelationOrder: 74, RukuCount: 6, BismillahPre: true, StartPage: 342, EndPage: 349},
	{Number: 24, NameAR: "النور", NameTranslit: "An-Noor", NameEN: "The Light", AyahCount: 64, StartGlobalAyah: 2792, RevelationPlace: "Madani", RevelationOrder: 102, RukuCount: 9, BismillahPre: true, StartPage: 350, EndPage: 359},
	{Number: 25, NameAR: "الفرقان", NameTranslit: "Al-Furqaan", NameEN: "The Criterion", AyahCount: 77, StartGlobalAyah: 2856, RevelationPlace: "Makki", RevelationOrder: 42, RukuCount: 6, BismillahPre: true, StartPage: 359, EndPage: 366},
	{Number: 26, NameAR: "الشعراء", NameTranslit: "Ash-Shu'araa", NameEN: "The Poets", AyahCount: 227, StartGlobalAyah: 2933, RevelationPlace: "Makki", RevelationOrder: 47, RukuCount: 11, BismillahPre: true, StartPage: 367, EndPage: 376},
	{Number: 27, NameAR: "النمل", NameTranslit: "An-Naml", NameEN: "The Ant", AyahCount: 93, StartGlobalAyah: 3160, RevelationPlace: "Makki", RevelationOrder: 48, RukuCount: 7, BismillahPre: true, StartPage: 377, EndPage: 385},
	{Number: 28, NameAR: "القصص", NameTranslit: "Al-Qasas", NameEN: "The Stories", AyahCount: 88, StartGlobalAyah: 3253, RevelationPlace: "Makki", RevelationOrder: 49, RukuCount: 8, BismillahPre: true, StartPage: 385, EndPage: 396},
	{Number: 29, NameAR: "العنكبوت", NameTranslit: "Al-Ankaboot", NameEN: "The Spider", AyahCount: 69, StartGlobalAyah: 3341, RevelationPlace: "Makki", RevelationOrder: 85, RukuCount: 7, BismillahPre: true, StartPage: 396, EndPage: 404},
	{Number: 30, NameAR: "الروم", NameTranslit: "Ar-Room", NameEN: "The Romans", AyahCount: 60, StartGlobalAyah: 3410, RevelationPlace: "Makki", RevelationOrder: 84, RukuCount: 6, BismillahPre: true, StartPage: 404, EndPage: 410},
	{Number: 31, NameAR: "لقمان", NameTranslit: "Luqman", NameEN: "Luqman", AyahCount: 34, StartGlobalAyah: 3470, RevelationPlace: "Makki", RevelationOrder: 57, RukuCount: 3, BismillahPre: true, StartPage: 411, EndPage: 414},
	{Number: 32, NameAR: "السجدة", NameTranslit: "As-Sajda", NameEN: "The Prostration", AyahCount: 30, StartGlobalAyah: 3504, RevelationPlace: "Makki", RevelationOrder: 75, RukuCount: 3, BismillahPre: true, StartPage: 415, EndPage: 417},
	{Number: 33, NameAR: "الأحزاب", NameTranslit: "Al-Ahzaab", NameEN: "The Clans", AyahCount: 73, StartGlobalAyah: 3534, RevelationPlace: "Madani", RevelationOrder: 90, RukuCount: 9, BismillahPre: true, StartPage: 418, EndPage: 427},
	{Number: 34, NameAR: "سبإ", NameTranslit: "Saba", NameEN: "Sheba", AyahCount: 54, StartGlobalAyah: 3607, RevelationPlace: "Makki", RevelationOrder: 58, RukuCount: 6, BismillahPre: true, StartPage: 428, EndPage: 434},
	{Number: 35, NameAR: "فاطر", NameTranslit: "Faatir", NameEN: "The Originator", AyahCount: 45, StartGlobalAyah: 3661, RevelationPlace: "Makki", RevelationOrder: 43, RukuCount: 5, BismillahPre: true, StartPage: 434, EndPage: 440},
	{Number: 36, NameAR: "يس", NameTranslit: "Yaseen", NameEN: "Yaseen", AyahCount: 83, StartGlobalAyah: 3706, RevelationPlace: "Makki", RevelationOrder: 41, RukuCount: 5, BismillahPre: true, StartPage: 440, EndPage: 445},
	{Number: 37, NameAR: "الصافات", NameTranslit: "As-Saaffaat", NameEN: "Those drawn up in Ranks", AyahCount: 182, StartGlobalAyah: 3789, RevelationPlace: "Makki", RevelationOrder: 56, RukuCount: 5, BismillahPre: true, StartPage: 446, EndPage: 452},
	{Number: 38, NameAR: "ص", NameTranslit: "Saad", NameEN: "The letter Saad", AyahCount: 88, StartGlobalAyah: 3971, RevelationPlace: "Makki", RevelationOrder: 38, RukuCount: 5, BismillahPre: true, StartPage: 453, EndPage: 458},
	{Number: 39, NameAR: "الزمر", NameTranslit: "Az-Zumar", NameEN: "The Groups", AyahCount: 75, StartGlobalAyah: 4059, RevelationPlace: "Makki", RevelationOrder: 59, RukuCount: 8, BismillahPre: true, StartPage: 458, EndPage: 467},
	{Number: 40, NameAR: "غافر", NameTranslit: "Al-Ghaafir", NameEN: "The Forgiver", AyahCount: 85, StartGlobalAyah: 4134, RevelationPlace: "Makki", RevelationOrder: 60, RukuCount: 9, BismillahPre: true, StartPage: 467, EndPage: 476},
	{Number: 41, NameAR: "فصلت", NameTranslit: "Fussilat", NameEN: "Explained in detail", AyahCount: 54, StartGlobalAyah: 4219, RevelationPlace: "Makki", RevelationOrder: 61, RukuCount: 6, BismillahPre: true, StartPage: 477, EndPage: 482},
	{Number: 42, NameAR: "الشورى", NameTranslit: "Ash-Shura", NameEN: "Consultation", AyahCount: 53, StartGlobalAyah: 4273, RevelationPlace: "Makki", RevelationOrder: 62, RukuCount: 5, BismillahPre: true, StartPage: 483, EndPage: 489},
	{Number: 43, NameAR: "الزخرف", NameTranslit: "Az-Zukhruf", NameEN: "Ornaments of gold", AyahCount: 89, StartGlobalAyah: 4326, RevelationPlace: "Makki", RevelationOrder: 63, RukuCount: 7, BismillahPre: true, StartPage: 489, EndPage: 495},
	{Number: 44, NameAR: "الدخان", NameTranslit: "Ad-Dukhaan", NameEN: "The Smoke", AyahCount: 59, StartGlobalAyah: 4415, RevelationPlace: "Makki", RevelationOrder: 64, RukuCount: 3, BismillahPre: true, StartPage: 496, EndPage: 498},
	{Number: 45, NameAR: "الجاثية", NameTranslit: "Al-Jaathiya", NameEN: "Crouching", AyahCount: 37, StartGlobalAyah: 4474, RevelationPlace: "Makki", RevelationOrder: 65, RukuCount: 4, BismillahPre: true, StartPage: 499, EndPage: 502},
	{Number: 46, NameAR: "الأحقاف", NameTranslit: "Al-Ahqaf", NameEN: "The Dunes", AyahCount: 35, StartGlobalAyah: 4511, RevelationPlace: "Makki", RevelationOrder: 66, RukuCount: 4, BismillahPre: true, StartPage: 502, EndPage: 506},
	{Number: 47, NameAR: "محمد", NameTranslit: "Muhammad", NameEN: "Muhammad", AyahCount: 38, StartGlobalAyah: 4546, RevelationPlace: "Madani", RevelationOrder: 95, RukuCount: 4, BismillahPre: true, StartPage: 507, EndPage: 510},
	{Number: 48, NameAR: "الفتح", NameTranslit: "Al-Fath", NameEN: "The Victory", AyahCount: 29, StartGlobalAyah: 4584, RevelationPlace: "Madani", RevelationOrder: 111, RukuCount: 4, BismillahPre: true, StartPage: 511, EndPage: 515},
	{Number: 49, NameAR: "الحجرات", NameTranslit: "Al-Hujuraat", NameEN: "The Inner Apartments", AyahCount: 18, StartGlobalAyah: 4613, RevelationPlace: "Madani", RevelationOrder: 106, RukuCount: 2, BismillahPre: true, StartPage: 515, EndPage: 517},
	{Number: 50, NameAR: "ق", NameTranslit: "Qaaf", NameEN: "The letter Qaaf", AyahCount: 45, StartGlobalAyah: 4631, RevelationPlace: "Makki", RevelationOrder: 34, RukuCount: 3, BismillahPre: true, StartPage: 518, EndPage: 520},
	{Number: 51, NameAR: "الذاريات", NameTranslit: "Adh-Dhaariyat", NameEN: "The Winnowing Winds", AyahCount: 60, StartGlobalAyah: 4676, RevelationPlace: "Makki", RevelationOrder: 67, RukuCount: 3, BismillahPre: true, StartPage: 520, EndPage: 523},
	{Number: 52, NameAR: "الطور", NameTranslit: "At-Tur", NameEN: "The Mount", AyahCount: 49, StartGlobalAyah: 4736, RevelationPlace: "Makki", RevelationOrder: 76, RukuCount: 2, BismillahPre: true, StartPage: 523, EndPage: 525},
	{Number: 53, NameAR: "النجم", NameTranslit: "An-Najm", NameEN: "The Star", AyahCount: 62, StartGlobalAyah: 4785, RevelationPlace: "Makki", RevelationOrder: 23, RukuCount: 3, BismillahPre: true, StartPage: 526, EndPage: 528},
	{Number: 54, NameAR: "القمر", NameTranslit: "Al-Qamar", NameEN: "The Moon", AyahCount: 55, StartGlobalAyah: 4847, RevelationPlace: "Makki", RevelationOrder: 37, RukuCount: 3, BismillahPre: true, StartPage: 528, EndPage: 531},
	{Number: 55, NameAR: "الرحمن", NameTranslit: "Ar-Rahmaan", NameEN: "The Beneficent", AyahCount: 78, StartGlobalAyah: 4902, RevelationPlace: "Madani", RevelationOrder: 97, RukuCount: 3, BismillahPre: true, StartPage: 531, EndPage: 534},
	{Number: 56, NameAR: "الواقعة", NameTranslit: "Al-Waaqia", NameEN: "The Inevitable", AyahCount: 96, StartGlobalAyah: 4980, RevelationPlace: "Makki", RevelationOrder: 46, RukuCount: 3, BismillahPre: true, StartPage: 534, EndPage: 537},
	{Number: 57, NameAR: "الحديد", NameTranslit: "Al-Hadid", NameEN: "The Iron", AyahCount: 29, StartGlobalAyah: 5076, RevelationPlace: "Madani", RevelationOrder: 94, RukuCount: 4, BismillahPre: true, StartPage: 537, EndPage: 541},
	{Number: 58, NameAR: "المجادلة", NameTranslit: "Al-Mujaadila", NameEN: "The Pleading Woman", AyahCount: 22, StartGlobalAyah: 5105, RevelationPlace: "Madani", RevelationOrder: 105, RukuCount: 3, BismillahPre: true, StartPage: 542, EndPage: 545},
	{Number: 59, NameAR: "الحشر", NameTranslit: "Al-Hashr", NameEN: "The Exile", AyahCount: 24, StartGlobalAyah: 5127, RevelationPlace: "Madani", RevelationOrder: 101, RukuCount: 3, BismillahPre: true, StartPage: 545, EndPage: 548},
	{Number: 60, NameAR: "الممتحنة", NameTranslit: "Al-Mumtahana", NameEN: "She that is to be examined", AyahCount: 13, StartGlobalAyah: 5151, RevelationPlace: "Madani", RevelationOrder: 91, RukuCount: 2, BismillahPre: true, StartPage: 549, EndPage: 551},
	{Number: 61, NameAR: "الصف", NameTranslit: "As-Saff", NameEN: "The Ranks", AyahCount: 14, StartGlobalAyah: 5164, RevelationPlace: "Madani", RevelationOrder: 109, RukuCount: 2, BismillahPre: true, StartPage: 551, EndPage: 552},
	{Number: 62, NameAR: "الجمعة", NameTranslit: "Al-Jumu'a", NameEN: "Friday", AyahCount: 11, StartGlobalAyah: 5178, RevelationPlace: "Madani", RevelationOrder: 110, RukuCount: 2, BismillahPre: true, StartPage: 553, EndPage: 554},
	{Number: 63, NameAR: "المنافقون", NameTranslit: "Al-Munaafiqoon", NameEN: "The Hypocrites", AyahCount: 11, StartGlobalAyah: 5189, RevelationPlace: "Madani", RevelationOrder: 104, RukuCount: 2, BismillahPre: true, StartPage: 554, EndPage: 555},
	{Number: 64, NameAR: "التغابن", NameTranslit: "At-Taghaabun", NameEN: "Mutual Disillusion", AyahCount: 18, StartGlobalAyah: 5200, RevelationPlace: "Madani", RevelationOrder: 108, RukuCount: 2, BismillahPre: true, StartPage: 556, EndPage: 557},
	{Number: 65, NameAR: "الطلاق", NameTranslit: "At-Talaaq", NameEN: "Divorce", AyahCount: 12, StartGlobalAyah: 5218, RevelationPlace: "Madani", RevelationOrder: 99, RukuCount: 2, BismillahPre: true, StartPage: 558, EndPage: 559},
	{Number: 66, NameAR: "التحريم", NameTranslit: "At-Tahrim", NameEN: "The Prohibition", AyahCount: 12, StartGlobalAyah: 5230, RevelationPlace: "Madani", RevelationOrder: 107, RukuCount: 2, BismillahPre: true, StartPage: 560, EndPage: 561},
	{Number: 67, NameAR: "الملك", NameTranslit: "Al-Mulk", NameEN: "The Sovereignty", AyahCount: 30, StartGlobalAyah: 5242, RevelationPlace: "Makki", RevelationOrder: 77, RukuCount: 2, BismillahPre: true, StartPage: 562, EndPage: 564},
	{Number: 68, NameAR: "القلم", NameTranslit: "Al-Qalam", NameEN: "The Pen", AyahCount: 52, StartGlobalAyah: 5272, RevelationPlace: "Makki", RevelationOrder: 2, RukuCount: 2, BismillahPre: true, StartPage: 564, EndPage: 566},
	{Number: 69, NameAR: "الحاقة", NameTranslit: "Al-Haaqqa", NameEN: "The Reality", AyahCount: 52, StartGlobalAyah: 5324, RevelationPlace: "Makki", RevelationOrder: 78, RukuCount: 2, BismillahPre: true, StartPage: 566, EndPage: 568},
	{Number: 70, NameAR: "المعارج", NameTranslit: "Al-Ma'aarij", NameEN: "The Ascending Stairways", AyahCount: 44, StartGlobalAyah: 5376, RevelationPlace: "Makki", RevelationOrder: 79, RukuCount: 2, BismillahPre: true, StartPage: 568, EndPage: 570},
	{Number: 71, NameAR: "نوح", NameTranslit: "Nooh", NameEN: "Noah", AyahCount: 28, StartGlobalAyah: 5420, RevelationPlace: "Makki", RevelationOrder: 71, RukuCount: 2, BismillahPre: true, StartPage: 570, EndPage: 571},
	{Number: 72, NameAR: "الجن", NameTranslit: "Al-Jinn", NameEN: "The Jinn", AyahCount: 28, StartGlobalAyah: 5448, RevelationPlace: "Makki", RevelationOrder: 40, RukuCount: 2, BismillahPre: true, StartPage: 572, EndPage: 573},
	{Number: 73, NameAR: "المزمل", NameTranslit: "Al-Muzzammil", NameEN: "The Enshrouded One", AyahCount: 20, StartGlobalAyah: 5476, RevelationPlace: "Makki", RevelationOrder: 3, RukuCount: 2, BismillahPre: true, StartPage: 574, EndPage: 575},
	{Number: 74, NameAR: "المدثر", NameTranslit: "Al-Muddaththir", NameEN: "The Cloaked One", AyahCount: 56, StartGlobalAyah: 5496, RevelationPlace: "Makki", RevelationOrder: 4, RukuCount: 2, BismillahPre: true, StartPage: 575, EndPage: 577},
	{Number: 75, NameAR: "القيامة", NameTranslit: "Al-Qiyaama", NameEN: "The Resurrection", AyahCount: 40, StartGlobalAyah: 5552, RevelationPlace: "Makki", RevelationOrder: 31, RukuCount: 2, BismillahPre: true, StartPage: 577, EndPage: 578},
	{Number: 76, NameAR: "الانسان", NameTranslit: "Al-Insaan", NameEN: "Man", AyahCount: 31, StartGlobalAyah: 5592, RevelationPlace: "Madani", RevelationOrder: 98, RukuCount: 2, BismillahPre: true, StartPage: 578, EndPage: 580},
	{Number: 77, NameAR: "المرسلات", NameTranslit: "Al-Mursalaat", NameEN: "The Emissaries", AyahCount: 50, StartGlobalAyah: 5623, RevelationPlace: "Makki", RevelationOrder: 33, RukuCount: 2, BismillahPre: true, StartPage: 580, EndPage: 581},
	{Number: 78, NameAR: "النبإ", NameTranslit: "An-Naba", NameEN: "The Announcement", AyahCount: 40, StartGlobalAyah: 5673, RevelationPlace: "Makki", RevelationOrder: 80, RukuCount: 2, BismillahPre: true, StartPage: 582, EndPage: 583},
	{Number: 79, NameAR: "النازعات", NameTranslit: "An-Naazi'aat", NameEN: "Those who drag forth", AyahCount: 46, StartGlobalAyah: 5713, RevelationPlace: "Makki", RevelationOrder: 81, RukuCount: 2, BismillahPre: true, StartPage: 583, EndPage: 584},
	{Number: 80, NameAR: "عبس", NameTranslit: "Abasa", NameEN: "He frowned", AyahCount: 42, StartGlobalAyah: 5759, RevelationPlace: "Makki", RevelationOrder: 24, RukuCount: 1, BismillahPre: true, StartPage: 585, EndPage: 585},
	{Number: 81, NameAR: "التكوير", NameTranslit: "At-Takwir", NameEN: "The Overthrowing", AyahCount: 29, StartGlobalAyah: 5801, RevelationPlace: "Makki", RevelationOrder: 7, RukuCount: 1, BismillahPre: true, StartPage: 586, EndPage: 586},
	{Number: 82, NameAR: "الإنفطار", NameTranslit: "Al-Infitaar", NameEN: "The Cleaving", AyahCount: 19, StartGlobalAyah: 5830, RevelationPlace: "Makki", RevelationOrder: 82, RukuCount: 1, BismillahPre: true, StartPage: 587, EndPage: 587},
	{Number: 83, NameAR: "المطففين", NameTranslit: "Al-Mutaffifin", NameEN: "Defrauding", AyahCount: 36, StartGlobalAyah: 5849, RevelationPlace: "Makki", RevelationOrder: 86, RukuCount: 1, BismillahPre: true, StartPage: 587, EndPage: 589},
	{Number: 84, NameAR: "الإنشقاق", NameTranslit: "Al-Inshiqaaq", NameEN: "The Splitting Open", AyahCount: 25, StartGlobalAyah: 5885, RevelationPlace: "Makki", RevelationOrder: 83, RukuCount: 1, BismillahPre: true, StartPage: 589, EndPage: 589},
	{Number: 85, NameAR: "البروج", NameTranslit: "Al-Burooj", NameEN: "The Constellations", AyahCount: 22, StartGlobalAyah: 5910, RevelationPlace: "Makki", RevelationOrder: 27, RukuCount: 1, BismillahPre: true, StartPage: 590, EndPage: 590},
	{Number: 86, NameAR: "الطارق", NameTranslit: "At-Taariq", NameEN: "The Morning Star", AyahCount: 17, StartGlobalAyah: 5932, RevelationPlace: "Makki", RevelationOrder: 36, RukuCount: 1, BismillahPre: true, StartPage: 591, EndPage: 591},
	{Number: 87, NameAR: "الأعلى", NameTranslit: "Al-A'laa", NameEN: "The Most High", AyahCount: 19, StartGlobalAyah: 5949, RevelationPlace: "Makki", RevelationOrder: 8, RukuCount: 1, BismillahPre: true, StartPage: 591, EndPage: 592},
	{Number: 88, NameAR: "الغاشية", NameTranslit: "Al-Ghaashiya", NameEN: "The Overwhelming", AyahCount: 26, StartGlobalAyah: 5968, RevelationPlace: "Makki", RevelationOrder: 68, RukuCount: 1, BismillahPre: true, StartPage: 592, EndPage: 592},
	{Number: 89, NameAR: "الفجر", NameTranslit: "Al-Fajr", NameEN: "The Dawn", AyahCount: 30, StartGlobalAyah: 5994, RevelationPlace: "Makki", RevelationOrder: 10, RukuCount: 1, BismillahPre: true, StartPage: 593, EndPage: 594},
	{Number: 90, NameAR: "البلد", NameTranslit: "Al-Balad", NameEN: "The City", AyahCount: 20, StartGlobalAyah: 6024, RevelationPlace: "Makki", RevelationOrder: 35, RukuCount: 1, BismillahPre: true, StartPage: 594, EndPage: 594},
	{Number: 91, NameAR: "الشمس", NameTranslit: "Ash-Shams", NameEN: "The Sun", AyahCount: 15, StartGlobalAyah: 6044, RevelationPlace: "Makki", RevelationOrder: 26, RukuCount: 1, BismillahPre: true, StartPage: 595, EndPage: 595},
	{Number: 92, NameAR: "الليل", NameTranslit: "Al-Lail", NameEN: "The Night", AyahCount: 21, StartGlobalAyah: 6059, RevelationPlace: "Makki", RevelationOrder: 9, RukuCount: 1, BismillahPre: true, StartPage: 595, EndPage: 596},
	{Number: 93, NameAR: "الضحى", NameTranslit: "Ad-Dhuhaa", NameEN: "The Morning Hours", AyahCount: 11, StartGlobalAyah: 6080, RevelationPlace: "Makki", RevelationOrder: 11, RukuCount: 1, BismillahPre: true, StartPage: 596, EndPage: 596},
	{Number: 94, NameAR: "الشرح", NameTranslit: "Ash-Sharh", NameEN: "The Consolation", AyahCount: 8, StartGlobalAyah: 6091, RevelationPlace: "Makki", RevelationOrder: 12, RukuCount: 1, BismillahPre: true, StartPage: 596, EndPage: 596},
	{Number: 95, NameAR: "التين", NameTranslit: "At-Tin", NameEN: "The Fig", AyahCount: 8, StartGlobalAyah: 6099, RevelationPlace: "Makki", RevelationOrder: 28, RukuCount: 1, BismillahPre: true, StartPage: 597, EndPage: 597},
	{Number: 96, NameAR: "العلق", NameTranslit: "Al-Alaq", NameEN: "The Clot", AyahCount: 19, StartGlobalAyah: 6107, RevelationPlace: "Makki", RevelationOrder: 1, RukuCount: 1, BismillahPre: true, StartPage: 597, EndPage: 597},
	{Number: 97, NameAR: "القدر", NameTranslit: "Al-Qadr", NameEN: "The Power, Fate", AyahCount: 5, StartGlobalAyah: 6126, RevelationPlace: "Makki", RevelationOrder: 25, RukuCount: 1, BismillahPre: true, StartPage: 598, EndPage: 598},
	{Number: 98, NameAR: "البينة", NameTranslit: "Al-Bayyina", NameEN: "The Evidence", AyahCount: 8, StartGlobalAyah: 6131, RevelationPlace: "Madani", RevelationOrder: 100, RukuCount: 1, BismillahPre: true, StartPage: 598, EndPage: 599},
	{Number: 99, NameAR: "الزلزلة", NameTranslit: "Az-Zalzala", NameEN: "The Earthquake", AyahCount: 8, StartGlobalAyah: 6139, RevelationPlace: "Madani", RevelationOrder: 93, RukuCount: 1, BismillahPre: true, StartPage: 599, EndPage: 599},
	{Number: 100, NameAR: "العاديات", NameTranslit: "Al-Aadiyaat", NameEN: "The Chargers", AyahCount: 11, StartGlobalAyah: 6147, RevelationPlace: "Makki", RevelationOrder: 14, RukuCount: 1, BismillahPre: true, StartPage: 599, EndPage: 600},
	{Number: 101, NameAR: "القارعة", NameTranslit: "Al-Qaari'a", NameEN: "The Calamity", AyahCount: 11, StartGlobalAyah: 6158, RevelationPlace: "Makki", RevelationOrder: 30, RukuCount: 1, BismillahPre: true, StartPage: 600, EndPage: 600},
	{Number: 102, NameAR: "التكاثر", NameTranslit: "At-Takaathur", NameEN: "Competition", AyahCount: 8, StartGlobalAyah: 6169, RevelationPlace: "Makki", RevelationOrder: 16, RukuCount: 1, BismillahPre: true, StartPage: 600, EndPage: 600},
	{Number: 103, NameAR: "العصر", NameTranslit: "Al-Asr", NameEN: "The Declining Day, Epoch", AyahCount: 3, StartGlobalAyah: 6177, RevelationPlace: "Makki", RevelationOrder: 13, RukuCount: 1, BismillahPre: true, StartPage: 601, EndPage: 601},
	{Number: 104, NameAR: "الهمزة", NameTranslit: "Al-Humaza", NameEN: "The Traducer", AyahCount: 9, StartGlobalAyah: 6180, RevelationPlace: "Makki", RevelationOrder: 32, RukuCount: 1, BismillahPre: true, StartPage: 601, EndPage: 601},
	{Number: 105, NameAR: "الفيل", NameTranslit: "Al-Fil", NameEN: "The Elephant", AyahCount: 5, StartGlobalAyah: 6189, RevelationPlace: "Makki", RevelationOrder: 19, RukuCount: 1, BismillahPre: true, StartPage: 601, EndPage: 601},
	{Number: 106, NameAR: "قريش", NameTranslit: "Quraish", NameEN: "Quraysh", AyahCount: 4, StartGlobalAyah: 6194, RevelationPlace: "Makki", RevelationOrder: 29, RukuCount: 1, BismillahPre: true, StartPage: 602, EndPage: 602},
	{Number: 107, NameAR: "الماعون", NameTranslit: "Al-Maa'un", NameEN: "Almsgiving", AyahCount: 7, StartGlobalAyah: 6198, RevelationPlace: "Makki", RevelationOrder: 17, RukuCount: 1, BismillahPre: true, StartPage: 602, EndPage: 602},
	{Number: 108, NameAR: "الكوثر", NameTranslit: "Al-Kawthar", NameEN: "Abundance", AyahCount: 3, StartGlobalAyah: 6205, RevelationPlace: "Makki", RevelationOrder: 15, RukuCount: 1, BismillahPre: true, StartPage: 602, EndPage: 602},
	{Number: 109, NameAR: "الكافرون", NameTranslit: "Al-Kaafiroon", NameEN: "The Disbelievers", AyahCount: 6, StartGlobalAyah: 6208, RevelationPlace: "Makki", RevelationOrder: 18, RukuCount: 1, BismillahPre: true, StartPage: 603, EndPage: 603},
	{Number: 110, NameAR: "النصر", NameTranslit: "An-Nasr", NameEN: "Divine Support", AyahCount: 3, StartGlobalAyah: 6214, RevelationPlace: "Madani", RevelationOrder: 114, RukuCount: 1, BismillahPre: true, StartPage: 603, EndPage: 603},
	{Number: 111, NameAR: "المسد", NameTranslit: "Al-Masad", NameEN: "The Palm Fibre", AyahCount: 5, StartGlobalAyah: 6217, RevelationPlace: "Makki", RevelationOrder: 6, RukuCount: 1, BismillahPre: true, StartPage: 603, EndPage: 603},
	{Number: 112, NameAR: "الإخلاص", NameTranslit: "Al-Ikhlaas", NameEN: "Sincerity", AyahCount: 4, StartGlobalAyah: 6222, RevelationPlace: "Makki", RevelationOrder: 22, RukuCount: 1, BismillahPre: true, StartPage: 604, EndPage: 604},
	{Number: 113, NameAR: "الفلق", NameTranslit: "Al-Falaq", NameEN: "The Dawn", AyahCount: 5, StartGlobalAyah: 6226, RevelationPlace: "Makki", RevelationOrder: 20, RukuCount: 1, BismillahPre: true, StartPage: 604, EndPage: 604},
	{Number: 114, NameAR: "الناس", NameTranslit: "An-Naas", NameEN: "Mankind", AyahCount: 6, StartGlobalAyah: 6231, RevelationPlace: "Makki", RevelationOrder: 21, RukuCount: 1, BismillahPre: true, StartPage: 604, EndPage: 604},
}

var canonicalJuzStarts = [TotalJuz]AyahCoord{
	{1, 1}, {2, 142}, {2, 253}, {3, 93}, {4, 24},
	{4, 148}, {5, 82}, {6, 111}, {7, 88}, {8, 41},
	{9, 93}, {11, 6}, {12, 53}, {15, 1}, {17, 1},
	{18, 75}, {21, 1}, {23, 1}, {25, 21}, {27, 56},
	{29, 46}, {33, 31}, {36, 28}, {39, 32}, {41, 47},
	{46, 1}, {51, 31}, {58, 1}, {67, 1}, {78, 1},
}

var canonicalMadaniPageStarts = [TotalMadaniPages]AyahCoord{
	{1, 1}, {2, 1}, {2, 6}, {2, 17}, {2, 25}, {2, 30}, {2, 38}, {2, 49},
	{2, 58}, {2, 62}, {2, 70}, {2, 77}, {2, 84}, {2, 89}, {2, 94}, {2, 102},
	{2, 106}, {2, 113}, {2, 120}, {2, 127}, {2, 135}, {2, 142}, {2, 146}, {2, 154},
	{2, 164}, {2, 170}, {2, 177}, {2, 182}, {2, 187}, {2, 191}, {2, 197}, {2, 203},
	{2, 211}, {2, 216}, {2, 220}, {2, 225}, {2, 231}, {2, 234}, {2, 238}, {2, 246},
	{2, 249}, {2, 253}, {2, 257}, {2, 260}, {2, 265}, {2, 270}, {2, 275}, {2, 282},
	{2, 283}, {3, 1}, {3, 10}, {3, 16}, {3, 23}, {3, 30}, {3, 38}, {3, 46},
	{3, 53}, {3, 62}, {3, 71}, {3, 78}, {3, 84}, {3, 92}, {3, 101}, {3, 109},
	{3, 116}, {3, 122}, {3, 133}, {3, 141}, {3, 149}, {3, 154}, {3, 158}, {3, 166},
	{3, 174}, {3, 181}, {3, 187}, {3, 195}, {4, 1}, {4, 7}, {4, 12}, {4, 15},
	{4, 20}, {4, 24}, {4, 27}, {4, 34}, {4, 38}, {4, 45}, {4, 52}, {4, 60},
	{4, 66}, {4, 75}, {4, 80}, {4, 87}, {4, 92}, {4, 95}, {4, 102}, {4, 106},
	{4, 114}, {4, 122}, {4, 128}, {4, 135}, {4, 141}, {4, 148}, {4, 155}, {4, 163},
	{4, 171}, {4, 176}, {5, 3}, {5, 6}, {5, 10}, {5, 14}, {5, 18}, {5, 24},
	{5, 32}, {5, 37}, {5, 42}, {5, 46}, {5, 51}, {5, 58}, {5, 65}, {5, 71},
	{5, 77}, {5, 83}, {5, 90}, {5, 96}, {5, 104}, {5, 109}, {5, 114}, {6, 1},
	{6, 9}, {6, 19}, {6, 28}, {6, 36}, {6, 45}, {6, 53}, {6, 60}, {6, 69},
	{6, 74}, {6, 82}, {6, 91}, {6, 95}, {6, 102}, {6, 111}, {6, 119}, {6, 125},
	{6, 132}, {6, 138}, {6, 143}, {6, 147}, {6, 152}, {6, 158}, {7, 1}, {7, 12},
	{7, 23}, {7, 31}, {7, 38}, {7, 44}, {7, 52}, {7, 58}, {7, 68}, {7, 74},
	{7, 82}, {7, 88}, {7, 96}, {7, 105}, {7, 121}, {7, 131}, {7, 138}, {7, 144},
	{7, 150}, {7, 156}, {7, 160}, {7, 164}, {7, 171}, {7, 179}, {7, 188}, {7, 196},
	{8, 1}, {8, 9}, {8, 17}, {8, 26}, {8, 34}, {8, 41}, {8, 46}, {8, 53},
	{8, 62}, {8, 70}, {9, 1}, {9, 7}, {9, 14}, {9, 21}, {9, 27}, {9, 32},
	{9, 37}, {9, 41}, {9, 48}, {9, 55}, {9, 62}, {9, 69}, {9, 73}, {9, 80},
	{9, 87}, {9, 94}, {9, 100}, {9, 107}, {9, 112}, {9, 118}, {9, 123}, {10, 1},
	{10, 7}, {10, 15}, {10, 21}, {10, 26}, {10, 34}, {10, 43}, {10, 54}, {10, 62},
	{10, 71}, {10, 79}, {10, 89}, {10, 98}, {10, 107}, {11, 6}, {11, 13}, {11, 20},
	{11, 29}, {11, 38}, {11, 46}, {11, 54}, {11, 63}, {11, 72}, {11, 82}, {11, 89},
	{11, 98}, {11, 109}, {11, 118}, {12, 5}, {12, 15}, {12, 23}, {12, 31}, {12, 38},
	{12, 44}, {12, 53}, {12, 64}, {12, 70}, {12, 79}, {12, 87}, {12, 96}, {12, 104},
	{13, 1}, {13, 6}, {13, 14}, {13, 19}, {13, 29}, {13, 35}, {13, 43}, {14, 6},
	{14, 11}, {14, 19}, {14, 25}, {14, 34}, {14, 43}, {15, 1}, {15, 16}, {15, 32},
	{15, 52}, {15, 71}, {15, 91}, {16, 7}, {16, 15}, {16, 27}, {16, 35}, {16, 43},
	{16, 55}, {16, 65}, {16, 73}, {16, 80}, {16, 88}, {16, 94}, {16, 103}, {16, 111},
	{16, 119}, {17, 1}, {17, 8}, {17, 18}, {17, 28}, {17, 39}, {17, 50}, {17, 59},
	{17, 67}, {17, 76}, {17, 87}, {17, 97}, {17, 105}, {18, 5}, {18, 16}, {18, 21},
	{18, 28}, {18, 35}, {18, 46}, {18, 54}, {18, 62}, {18, 75}, {18, 84}, {18, 98},
	{19, 1}, {19, 12}, {19, 26}, {19, 39}, {19, 52}, {19, 65}, {19, 77}, {19, 96},
	{20, 13}, {20, 38}, {20, 52}, {20, 65}, {20, 77}, {20, 88}, {20, 99}, {20, 114},
	{20, 126}, {21, 1}, {21, 11}, {21, 25}, {21, 36}, {21, 45}, {21, 58}, {21, 73},
	{21, 82}, {21, 91}, {21, 102}, {22, 1}, {22, 6}, {22, 16}, {22, 24}, {22, 31},
	{22, 39}, {22, 47}, {22, 56}, {22, 65}, {22, 73}, {23, 1}, {23, 18}, {23, 28},
	{23, 43}, {23, 60}, {23, 75}, {23, 90}, {23, 105}, {24, 1}, {24, 11}, {24, 21},
	{24, 28}, {24, 32}, {24, 37}, {24, 44}, {24, 54}, {24, 59}, {24, 62}, {25, 3},
	{25, 12}, {25, 21}, {25, 33}, {25, 44}, {25, 56}, {25, 68}, {26, 1}, {26, 20},
	{26, 40}, {26, 61}, {26, 84}, {26, 112}, {26, 137}, {26, 160}, {26, 184}, {26, 207},
	{27, 1}, {27, 14}, {27, 23}, {27, 36}, {27, 45}, {27, 56}, {27, 64}, {27, 77},
	{27, 89}, {28, 6}, {28, 14}, {28, 22}, {28, 29}, {28, 36}, {28, 44}, {28, 51},
	{28, 60}, {28, 71}, {28, 78}, {28, 85}, {29, 7}, {29, 15}, {29, 24}, {29, 31},
	{29, 39}, {29, 46}, {29, 53}, {29, 64}, {30, 6}, {30, 16}, {30, 25}, {30, 33},
	{30, 42}, {30, 51}, {31, 1}, {31, 12}, {31, 20}, {31, 29}, {32, 1}, {32, 12},
	{32, 21}, {33, 1}, {33, 7}, {33, 16}, {33, 23}, {33, 31}, {33, 36}, {33, 44},
	{33, 51}, {33, 55}, {33, 63}, {34, 1}, {34, 8}, {34, 15}, {34, 23}, {34, 32},
	{34, 40}, {34, 49}, {35, 4}, {35, 12}, {35, 19}, {35, 31}, {35, 39}, {35, 45},
	{36, 13}, {36, 28}, {36, 41}, {36, 55}, {36, 71}, {37, 1}, {37, 25}, {37, 52},
	{37, 77}, {37, 103}, {37, 127}, {37, 154}, {38, 1}, {38, 17}, {38, 27}, {38, 43},
	{38, 62}, {38, 84}, {39, 6}, {39, 11}, {39, 22}, {39, 32}, {39, 41}, {39, 48},
	{39, 57}, {39, 68}, {39, 75}, {40, 8}, {40, 17}, {40, 26}, {40, 34}, {40, 41},
	{40, 50}, {40, 59}, {40, 67}, {40, 78}, {41, 1}, {41, 12}, {41, 21}, {41, 30},
	{41, 39}, {41, 47}, {42, 1}, {42, 11}, {42, 16}, {42, 23}, {42, 32}, {42, 45},
	{42, 52}, {43, 11}, {43, 23}, {43, 34}, {43, 48}, {43, 61}, {43, 74}, {44, 1},
	{44, 19}, {44, 40}, {45, 1}, {45, 14}, {45, 23}, {45, 33}, {46, 6}, {46, 15},
	{46, 21}, {46, 29}, {47, 1}, {47, 12}, {47, 20}, {47, 30}, {48, 1}, {48, 10},
	{48, 16}, {48, 24}, {48, 29}, {49, 5}, {49, 12}, {50, 1}, {50, 16}, {50, 36},
	{51, 7}, {51, 31}, {51, 52}, {52, 15}, {52, 32}, {53, 1}, {53, 27}, {53, 45},
	{54, 7}, {54, 28}, {54, 50}, {55, 17}, {55, 41}, {55, 68}, {56, 17}, {56, 51},
	{56, 77}, {57, 4}, {57, 12}, {57, 19}, {57, 25}, {58, 1}, {58, 7}, {58, 12},
	{58, 22}, {59, 4}, {59, 10}, {59, 17}, {60, 1}, {60, 6}, {60, 12}, {61, 6},
	{62, 1}, {62, 9}, {63, 5}, {64, 1}, {64, 10}, {65, 1}, {65, 6}, {66, 1},
	{66, 8}, {67, 1}, {67, 13}, {67, 27}, {68, 16}, {68, 43}, {69, 9}, {69, 35},
	{70, 11}, {70, 40}, {71, 11}, {72, 1}, {72, 14}, {73, 1}, {73, 20}, {74, 18},
	{74, 48}, {75, 20}, {76, 6}, {76, 26}, {77, 20}, {78, 1}, {78, 31}, {79, 16},
	{80, 1}, {81, 1}, {82, 1}, {83, 7}, {83, 35}, {85, 1}, {86, 1}, {87, 16},
	{89, 1}, {89, 24}, {91, 1}, {92, 15}, {95, 1}, {97, 1}, {98, 8}, {100, 10},
	{103, 1}, {106, 1}, {109, 1}, {112, 1},
}

var canonicalSajdahs = [TotalSajdahs]SajdahMeta{
	{Number: 1, Surah: 7, Ayah: 206, Type: "recommended"},
	{Number: 2, Surah: 13, Ayah: 15, Type: "recommended"},
	{Number: 3, Surah: 16, Ayah: 50, Type: "recommended"},
	{Number: 4, Surah: 17, Ayah: 109, Type: "recommended"},
	{Number: 5, Surah: 19, Ayah: 58, Type: "recommended"},
	{Number: 6, Surah: 22, Ayah: 18, Type: "recommended"},
	{Number: 7, Surah: 22, Ayah: 77, Type: "recommended"},
	{Number: 8, Surah: 25, Ayah: 60, Type: "recommended"},
	{Number: 9, Surah: 27, Ayah: 26, Type: "recommended"},
	{Number: 10, Surah: 32, Ayah: 15, Type: "obligatory"},
	{Number: 11, Surah: 38, Ayah: 24, Type: "recommended"},
	{Number: 12, Surah: 41, Ayah: 38, Type: "obligatory"},
	{Number: 13, Surah: 53, Ayah: 62, Type: "obligatory"},
	{Number: 14, Surah: 84, Ayah: 21, Type: "recommended"},
	{Number: 15, Surah: 96, Ayah: 19, Type: "obligatory"},
}
