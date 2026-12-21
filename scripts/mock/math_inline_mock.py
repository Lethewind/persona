"""Formulas inside lines of text, for where they sit on the line (#36057; docs/apple/ios.md "Math and diagrams").

MOCK_MATH_INLINE=1: a finished Agents chat, 「行内公式」, whose reply has inline formulas (one letter, subscripts, a sub-
and superscript, a sum, a fraction) in Chinese and English lines, in list items, next to inline code, and inside bold,
italics, strikethrough and a link (#36113). Moved out of mock_hub.py (#36131 had put the switch there).
"""
import os

HELP = "MOCK_MATH_INLINE=1  an Agents chat whose reply has inline formulas in its lines, list items, bold, italics, strikethrough and a link (#36057, #36113)"
SESSION = "a1f3c2d4-0000-4000-8000-0000000ba5e1"
REPLY = (
    "预报按格点算，每个格点的降雨量记作 $L_i$，整片区域的预算是 $B_{kv}$。\n\n"
    "- 每小时汇总一次 $\\sum L_i$，超过预算 $K$ 就提醒。\n"
    "- 方差按 $x_i^2$ 累加，占比写成 $\\frac{a}{b}$，**粗体里的 $L_i$** 和 `rain_mm` 并排也对齐。\n"
    "- 求和带上下限：$\\sum_{i=1}^{n} x_i$，括号写法 \\(e^{-z}\\) 也一样。\n"
    "- 别的写法里也要有：*斜体里的 $x_i^2$*、~~删除线里的 $K$~~、[链接里的 $B_{kv}$](https://example.com/budget)、**$\\frac{a}{b}$** 单独加粗。\n\n"
    "In English: the total $\\sum L_i$ stays under $B_{kv}$, with $K$ grid cells and a share of $\\frac{a}{b}$ each.")


def register(d):
    d.help(HELP)
    if os.environ.get("MOCK_MATH_INLINE") != "1":
        return
    hub = d.hub
    hub.SESSIONS.append(hub.sess("macbook", SESSION, "行内公式", "/Users/me/code/weather", "done", "read", "weather", 1, "read", 9, 3,
                                 "公式都在行里。"))
    hub.ITEMS[SESSION] = [hub.it("user", "text", 2, text="用公式讲讲降雨预算怎么算"), hub.it("assistant", "text", 1, text=REPLY)]
