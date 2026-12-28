package source

import "testing"

func TestCleanAdRelPath(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "用户反馈的 QQHDTV 广告前缀 + 保留集号与配音标签",
			in:   "【高清剧集网发布 www.QQHDTV.com】中国医生3：急诊24小时[第01集][国语配音+中文字幕].The.Chinese.Doctor.S03.2019.1080p.WEB-DL.H264.AAC-ColorTV/中国医生.The.Chinese.Doctor.S03E01.2019.1080p.WEB-DL.H264.AAC-ColorTV.mkv",
			want: "中国医生3：急诊24小时[第01集][国语配音+中文字幕].The.Chinese.Doctor.S03.2019.1080p.WEB-DL.H264.AAC-ColorTV/中国医生.The.Chinese.Doctor.S03E01.2019.1080p.WEB-DL.H264.AAC-ColorTV.mkv",
		},
		{
			name: "高清影视之家发布 + 4ksj 前后缀",
			in:   "【高清影视之家发布 www.HDBTHD.com】戏台[120帧率版本][国语配音+中文字幕].The.Stage.2025.2160p.WEB-DL.H265.HDR.120fps.DTS5.1-DreamHD/[4ksj.net]唐探1900.Detective.Chinatown.2025.2160p[国语中字]-4K世界.mkv",
			want: "戏台[120帧率版本][国语配音+中文字幕].The.Stage.2025.2160p.WEB-DL.H265.HDR.120fps.DTS5.1-DreamHD/唐探1900.Detective.Chinatown.2025.2160p[国语中字].mkv",
		},
		{
			name: "UIndex 与 Torrenting 英文裸域名广告前缀",
			in:   "The.White.Lotus.2160p/www.UIndex.org    -    The White Lotus S03E07 Killer Instincts 2160p MAX WEB-DL-FLUX/www.Torrenting.com - The White Lotus S03E07.mkv",
			want: "The.White.Lotus.2160p/The White Lotus S03E07 Killer Instincts 2160p MAX WEB-DL-FLUX/The White Lotus S03E07.mkv",
		},
		{
			name: "BT世界网尾部域名括号 + 保留字幕语言后缀",
			in:   "The.Alabama.Solution.2025.HD1080P.AAC.H264.CHS.BTSJ6/The.Alabama.Solution.2025.HD1080P.AAC.H264.CHS.BT世界网.[www.btsj6.com].zh-CN.srt",
			want: "The.Alabama.Solution.2025.HD1080P.AAC.H264.CHS.BTSJ6/The.Alabama.Solution.2025.HD1080P.AAC.H264.CHS.zh-CN.srt",
		},
		{
			name: "保留合法年份/分辨率/制作组括号",
			in:   "The Smashing Machine (2025) [2160p] [4K] [WEB] [5.1]/28.Years.Later.2026[Ben The Men].mkv",
			want: "The Smashing Machine (2025) [2160p] [4K] [WEB] [5.1]/28.Years.Later.2026[Ben The Men].mkv",
		},
		{
			name: "严禁把英文片名里的 .Me. 误判为域名前缀",
			in:   "Now.You.See.Me.Now.You.Dont.2025.2160p/Now.You.See.Me.Now.You.Dont.2025.2160p.iT.WEB-DL.mkv",
			want: "Now.You.See.Me.Now.You.Dont.2025.2160p/Now.You.See.Me.Now.You.Dont.2025.2160p.iT.WEB-DL.mkv",
		},
		{
			name: "无广告时不改动末尾原有连字符",
			in:   "Eddington.2025.2160p/Eddington.2025.2160p[Ben The Men]-.mkv",
			want: "Eddington.2025.2160p/Eddington.2025.2160p[Ben The Men]-.mkv",
		},
		{
			name: "纯广告文件名安全回退不清空",
			in:   "【更多高清剧集下载请访问 www.BPHDTV.com】.nfo",
			want: "【更多高清剧集下载请访问 www.BPHDTV.com】.nfo",
		},
		{
			name: "夸克防和谐拆字加点目录自动还原",
			in:   "口.合.口.合.口.合.口.合.口.合.特.别/2026-12-06 第1期上.mkv",
			want: "哈哈哈哈哈特别/2026-12-06 第1期上.mkv",
		},
		{
			name: "夸克中文加点目录去点还原",
			in:   "花.儿.与.少.年.第.六.季/E01.mkv",
			want: "花儿与少年第六季/E01.mkv",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := CleanAdRelPath(tc.in); got != tc.want {
				t.Fatalf("\ngot:  %q\nwant: %q", got, tc.want)
			}
		})
	}
}

func TestExtractCleanShowTitle(t *testing.T) {
	got := ExtractCleanShowTitle("[综艺] 哈哈哈哈哈 特别篇(2026) [4K 10bit 60FPS][邓超 陈赫 鹿晗 范志毅] [更至最新] 更新20261221期")
	if got != "哈哈哈哈哈 特别篇 (2026)" {
		t.Fatalf("got %q", got)
	}
	got2 := ExtractCleanShowTitle("《哈哈哈哈哈 特别篇》20261221 更新至 -第 03 期下- [4K 60Fps]")
	if got2 != "哈哈哈哈哈 特别篇" {
		t.Fatalf("got2 %q", got2)
	}
}
