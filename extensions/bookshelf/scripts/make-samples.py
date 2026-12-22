#!/usr/bin/env python3
"""Write two public-domain sample books into a folder (default ~/Books), for trying the extension by hand:

- 论语（节选）.txt: GBK-encoded plain text with chapter headings (学而、为政).
- 古文四篇.epub: an EPUB 3 (nav + NCX) of 桃花源记、爱莲说、陋室铭、岳阳楼记.

Existing files with the same names are left alone.
"""
import os
import sys
import zipfile

XUEER = """子曰：学而时习之，不亦说乎？有朋自远方来，不亦乐乎？人不知而不愠，不亦君子乎？
有子曰：其为人也孝弟，而好犯上者，鲜矣；不好犯上，而好作乱者，未之有也。君子务本，本立而道生。孝弟也者，其为仁之本与！
子曰：巧言令色，鲜矣仁！
曾子曰：吾日三省吾身：为人谋而不忠乎？与朋友交而不信乎？传不习乎？
子曰：道千乘之国，敬事而信，节用而爱人，使民以时。
子曰：弟子入则孝，出则弟，谨而信，泛爱众，而亲仁。行有余力，则以学文。
子夏曰：贤贤易色；事父母，能竭其力；事君，能致其身；与朋友交，言而有信。虽曰未学，吾必谓之学矣。
子曰：君子不重则不威，学则不固。主忠信，无友不如己者，过则勿惮改。
曾子曰：慎终追远，民德归厚矣。
子禽问于子贡曰：夫子至于是邦也，必闻其政，求之与？抑与之与？子贡曰：夫子温、良、恭、俭、让以得之。夫子之求之也，其诸异乎人之求之与？
子曰：父在，观其志；父没，观其行；三年无改于父之道，可谓孝矣。
有子曰：礼之用，和为贵。先王之道，斯为美，小大由之。有所不行，知和而和，不以礼节之，亦不可行也。
有子曰：信近于义，言可复也；恭近于礼，远耻辱也；因不失其亲，亦可宗也。
子曰：君子食无求饱，居无求安，敏于事而慎于言，就有道而正焉，可谓好学也已。
子贡曰：贫而无谄，富而无骄，何如？子曰：可也。未若贫而乐，富而好礼者也。子贡曰：诗云：如切如磋，如琢如磨，其斯之谓与？子曰：赐也，始可与言诗已矣，告诸往而知来者。
子曰：不患人之不己知，患不知人也。"""

WEIZHENG = """子曰：为政以德，譬如北辰，居其所而众星共之。
子曰：诗三百，一言以蔽之，曰：思无邪。
子曰：道之以政，齐之以刑，民免而无耻；道之以德，齐之以礼，有耻且格。
子曰：吾十有五而志于学，三十而立，四十而不惑，五十而知天命，六十而耳顺，七十而从心所欲，不逾矩。
孟懿子问孝。子曰：无违。樊迟御，子告之曰：孟孙问孝于我，我对曰无违。樊迟曰：何谓也？子曰：生，事之以礼；死，葬之以礼，祭之以礼。
孟武伯问孝。子曰：父母唯其疾之忧。
子游问孝。子曰：今之孝者，是谓能养。至于犬马，皆能有养；不敬，何以别乎？
子夏问孝。子曰：色难。有事，弟子服其劳；有酒食，先生馔，曾是以为孝乎？
子曰：吾与回言终日，不违，如愚。退而省其私，亦足以发，回也不愚。
子曰：视其所以，观其所由，察其所安。人焉廋哉？人焉廋哉？
子曰：温故而知新，可以为师矣。
子曰：君子不器。
子贡问君子。子曰：先行其言而后从之。
子曰：君子周而不比，小人比而不周。
子曰：学而不思则罔，思而不学则殆。
子曰：攻乎异端，斯害也已。
子曰：由，诲女知之乎！知之为知之，不知为不知，是知也。
子张学干禄。子曰：多闻阙疑，慎言其余，则寡尤；多见阙殆，慎行其余，则寡悔。言寡尤，行寡悔，禄在其中矣。
哀公问曰：何为则民服？孔子对曰：举直错诸枉，则民服；举枉错诸直，则民不服。
季康子问：使民敬、忠以劝，如之何？子曰：临之以庄，则敬；孝慈，则忠；举善而教不能，则劝。
或谓孔子曰：子奚不为政？子曰：书云：孝乎惟孝，友于兄弟，施于有政。是亦为政，奚其为为政？
子曰：人而无信，不知其可也。大车无輗，小车无軏，其何以行之哉？
子张问：十世可知也？子曰：殷因于夏礼，所损益，可知也；周因于殷礼，所损益，可知也。其或继周者，虽百世，可知也。
子曰：非其鬼而祭之，谄也。见义不为，无勇也。"""

PIECES = [
    ("桃花源记", "陶渊明", """晋太元中，武陵人捕鱼为业。缘溪行，忘路之远近。忽逢桃花林，夹岸数百步，中无杂树，芳草鲜美，落英缤纷。渔人甚异之，复前行，欲穷其林。
林尽水源，便得一山，山有小口，仿佛若有光。便舍船，从口入。初极狭，才通人。复行数十步，豁然开朗。土地平旷，屋舍俨然，有良田、美池、桑竹之属。阡陌交通，鸡犬相闻。其中往来种作，男女衣着，悉如外人。黄发垂髫，并怡然自乐。
见渔人，乃大惊，问所从来。具答之。便要还家，设酒杀鸡作食。村中闻有此人，咸来问讯。自云先世避秦时乱，率妻子邑人来此绝境，不复出焉，遂与外人间隔。问今是何世，乃不知有汉，无论魏晋。此人一一为具言所闻，皆叹惋。余人各复延至其家，皆出酒食。停数日，辞去。此中人语云：不足为外人道也。
既出，得其船，便扶向路，处处志之。及郡下，诣太守，说如此。太守即遣人随其往，寻向所志，遂迷，不复得路。
南阳刘子骥，高尚士也，闻之，欣然规往。未果，寻病终。后遂无问津者。"""),
    ("爱莲说", "周敦颐", """水陆草木之花，可爱者甚蕃。晋陶渊明独爱菊。自李唐来，世人甚爱牡丹。予独爱莲之出淤泥而不染，濯清涟而不妖，中通外直，不蔓不枝，香远益清，亭亭净植，可远观而不可亵玩焉。
予谓菊，花之隐逸者也；牡丹，花之富贵者也；莲，花之君子者也。噫！菊之爱，陶后鲜有闻。莲之爱，同予者何人？牡丹之爱，宜乎众矣。"""),
    ("陋室铭", "刘禹锡", """山不在高，有仙则名。水不在深，有龙则灵。斯是陋室，惟吾德馨。苔痕上阶绿，草色入帘青。谈笑有鸿儒，往来无白丁。可以调素琴，阅金经。无丝竹之乱耳，无案牍之劳形。南阳诸葛庐，西蜀子云亭。孔子云：何陋之有？"""),
    ("岳阳楼记", "范仲淹", """庆历四年春，滕子京谪守巴陵郡。越明年，政通人和，百废具兴。乃重修岳阳楼，增其旧制，刻唐贤今人诗赋于其上，属予作文以记之。
予观夫巴陵胜状，在洞庭一湖。衔远山，吞长江，浩浩汤汤，横无际涯；朝晖夕阴，气象万千。此则岳阳楼之大观也，前人之述备矣。然则北通巫峡，南极潇湘，迁客骚人，多会于此，览物之情，得无异乎？
若夫淫雨霏霏，连月不开，阴风怒号，浊浪排空；日星隐曜，山岳潜形；商旅不行，樯倾楫摧；薄暮冥冥，虎啸猿啼。登斯楼也，则有去国怀乡，忧谗畏讥，满目萧然，感极而悲者矣。
至若春和景明，波澜不惊，上下天光，一碧万顷；沙鸥翔集，锦鳞游泳；岸芷汀兰，郁郁青青。而或长烟一空，皓月千里，浮光跃金，静影沉璧，渔歌互答，此乐何极！登斯楼也，则有心旷神怡，宠辱偕忘，把酒临风，其喜洋洋者矣。
嗟夫！予尝求古仁人之心，或异二者之为，何哉？不以物喜，不以己悲；居庙堂之高则忧其民；处江湖之远则忧其君。是进亦忧，退亦忧。然则何时而乐耶？其必曰：先天下之忧而忧，后天下之乐而乐乎。噫！微斯人，吾谁与归？
时六年九月十五日。"""),
]


def write_txt(folder):
    path = os.path.join(folder, "论语（节选）.txt")
    if os.path.exists(path):
        return path
    text = "论语（节选）\n作者：孔子弟子及再传弟子\n\n第一篇 学而\n" + XUEER + "\n\n第二篇 为政\n" + WEIZHENG + "\n"
    with open(path, "wb") as f:
        f.write(text.replace("\n", "\r\n").encode("gbk"))
    return path


def esc(s):
    return s.replace("&", "&amp;").replace("<", "&lt;").replace(">", "&gt;")


def write_epub(folder):
    path = os.path.join(folder, "古文四篇.epub")
    if os.path.exists(path):
        return path
    with zipfile.ZipFile(path, "w") as z:
        z.writestr(zipfile.ZipInfo("mimetype"), "application/epub+zip", compress_type=zipfile.ZIP_STORED)
        z.writestr("META-INF/container.xml", '<?xml version="1.0"?><container version="1.0" xmlns="urn:oasis:names:tc:opendocument:xmlns:container"><rootfiles><rootfile full-path="OEBPS/content.opf" media-type="application/oebps-package+xml"/></rootfiles></container>', compress_type=zipfile.ZIP_DEFLATED)
        items, spine, nav, ncx = [], [], [], []
        for i, (title, author, body) in enumerate(PIECES, 1):
            paras = "".join("<p>%s</p>" % esc(p) for p in body.split("\n"))
            doc = '<?xml version="1.0" encoding="utf-8"?><html xmlns="http://www.w3.org/1999/xhtml"><head><title>%s</title></head><body><h1>%s</h1><p class="author">%s</p>%s</body></html>' % (title, title, author, paras)
            z.writestr("OEBPS/c%d.xhtml" % i, doc, compress_type=zipfile.ZIP_DEFLATED)
            items.append('<item id="c%d" href="c%d.xhtml" media-type="application/xhtml+xml"/>' % (i, i))
            spine.append('<itemref idref="c%d"/>' % i)
            nav.append('<li><a href="c%d.xhtml">%s</a></li>' % (i, title))
            ncx.append('<navPoint id="n%d" playOrder="%d"><navLabel><text>%s</text></navLabel><content src="c%d.xhtml"/></navPoint>' % (i, i, title, i))
        z.writestr("OEBPS/nav.xhtml", '<?xml version="1.0" encoding="utf-8"?><html xmlns="http://www.w3.org/1999/xhtml" xmlns:epub="http://www.idpf.org/2007/ops"><head><title>目录</title></head><body><nav epub:type="toc"><h1>目录</h1><ol>%s</ol></nav></body></html>' % "".join(nav), compress_type=zipfile.ZIP_DEFLATED)
        z.writestr("OEBPS/toc.ncx", '<?xml version="1.0" encoding="utf-8"?><ncx xmlns="http://www.daisy.org/z3986/2005/ncx/" version="2005-1"><head/><docTitle><text>古文四篇</text></docTitle><navMap>%s</navMap></ncx>' % "".join(ncx), compress_type=zipfile.ZIP_DEFLATED)
        z.writestr("OEBPS/content.opf", '<?xml version="1.0" encoding="utf-8"?><package xmlns="http://www.idpf.org/2007/opf" version="3.0" unique-identifier="id"><metadata xmlns:dc="http://purl.org/dc/elements/1.1/"><dc:identifier id="id">persona-bookshelf-sample-guwen</dc:identifier><dc:title>古文四篇</dc:title><dc:creator>陶渊明 等</dc:creator><dc:language>zh</dc:language><meta property="dcterms:modified">2026-12-11T00:00:00Z</meta></metadata><manifest><item id="nav" href="nav.xhtml" media-type="application/xhtml+xml" properties="nav"/><item id="ncx" href="toc.ncx" media-type="application/x-dtbncx+xml"/>%s</manifest><spine toc="ncx">%s</spine></package>' % ("".join(items), "".join(spine)), compress_type=zipfile.ZIP_DEFLATED)
    return path


def main():
    folder = os.path.expanduser(sys.argv[1] if len(sys.argv) > 1 else "~/Books")
    os.makedirs(folder, exist_ok=True)
    print(write_txt(folder))
    print(write_epub(folder))


if __name__ == "__main__":
    main()
