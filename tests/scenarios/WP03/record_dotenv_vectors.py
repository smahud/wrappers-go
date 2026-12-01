#!/usr/bin/env python3
"""Records dotenv_vectors.json: python-dotenv load_dotenv() results for the nvidia/openrouter boot load (HOT-003).

Run from any directory OUTSIDE the reference tree (the reference tree is read-only and is never executed):

    python3 record_dotenv_vectors.py > dotenv_vectors.json

Each case presets the process environment, writes one or more .env files and calls
dotenv.load_dotenv(path) for each in order (override=False, interpolate=True are the defaults the
wrappers rely on). The recorded result is the final process environment.
"""
import json
import os
import sys
import tempfile

import dotenv
from dotenv import load_dotenv

CASES = []


def case(name, files, env=None):
    if isinstance(files, str):
        files = [files]
    CASES.append({"name": name, "files": files, "env": env or {}})


# quotes, comments and whitespace
case("plain", "A=1\nB=two words\n")
case("quoted_with_inline_comment", 'K="abc def" # primary\n')
case("single_quoted_with_inline_comment", "K='abc def' # primary\n")
case("quoted_hash_inside", 'K="a # b"\nL=\'c # d\'\n')
case("unquoted_inline_comment_space", "K=abc # note\n")
case("unquoted_inline_comment_tab", "K=abc\t# note\n")
case("unquoted_hash_no_space", "K=abc#note\n")
case("unquoted_hash_value_start", "K=#abc\n")
case("unquoted_hash_after_equal_space", "K= #abc\n")
case("unquoted_two_hashes", "K=a #b #c\n")
case("unquoted_trailing_space", "K=abc   \n")
case("unquoted_inner_spaces_then_comment", "K=a  b   # c\n")
case("quote_then_garbage_invalidates_line", 'K="x"y\nOK=1\n')
case("quote_then_garbage_single", "K='x'y\nOK=1\n")
case("unclosed_double", 'K="abc\nB=2\n')
case("unclosed_single", "K='abc\nB=2\n")
case("unclosed_double_multiline_swallows", 'K="abc\nB=2\nC="d"\n')
case("mixed_quote_ends", "K=\"abc'\nB=2\n")
case("empty_value", "K=\nL=1\n")
case("empty_quoted", 'K=""\nL=\'\'\n')
case("spaces_around_equal", "K = v\n")
case("space_before_equal_only", "K =v\n")
case("space_after_equal_only", "K= v\n")
case("leading_whitespace_line", "   K=v\n\tL=w\n")
case("comment_line", "# c\nK=1\n   # indented c\nL=2\n")
case("hash_key_line", "#K=1\nL=2\n")
case("blank_and_whitespace_lines", "\n   \n\t\nK=1\n\n")
case("no_trailing_newline", "K=1")
case("quoted_no_trailing_newline", 'K="x"')

# escapes
case("double_escapes", 'K="a\\nb\\tc\\\\d\\"e\\\'f\\ag\\bh\\fi\\rj\\vk"\n')
case("double_unknown_escape", 'K="a\\qb\\xc\\u0041d"\n')
case("single_escapes", "K='a\\nb\\\\c\\'d'\n")
case("single_quote_backslash_quote_escape", "K='it\\'s'\n")
case("double_backslash_quote_escape", 'K="say \\"hi\\""\n')
case("unclosed_escaped_quote_backtrack_single", "K='abc\\'\nB=2\n")
case("unclosed_escaped_quote_backtrack_double", 'K="abc\\"\nB=2\n')
case("escape_then_closing", 'K="a\\\\"\nB=2\n')
case("multiline_double", 'K="line1\nline2"\nB=2\n')
case("multiline_single", "K='line1\nline2'\nB=2\n")
case("unquoted_escape_untouched", "K=a\\nb\n")

# export / keys
case("export_prefix", "export K=1\nexport   L=2\n")
case("export_tab", "export\tK=1\n")
case("export_no_space_is_key", "exportK=1\n")
case("export_uppercase_is_key", "EXPORT K=1\n")
case("export_alone", "export\nK=1\n")
case("bare_name_no_equal", "FOO\nK=1\n")
case("bare_name_voids_earlier", "FOO=1\nFOO\nK=2\n")
case("bare_name_voids_then_set_again", "FOO=1\nFOO\nFOO=3\n")
case("quoted_key", "'A B'=1\nK=2\n")
case("quoted_key_empty", "''=1\nK=2\n")
case("quoted_key_unclosed", "'AB=1\nK=2\n")
case("double_quoted_key_is_error", '"AB"=1\nK=2\n')
case("equal_first_error", "=1\nK=2\n")
case("key_with_dot_dash", "a.b-c=1\n")
case("key_unicode", "ключ=значение\n")
case("duplicate_keys_last_wins", "A=1\nA=2\n")
case("value_with_equals", "A=b=c\n")
case("value_unicode", "A=héllo wörld\nB=\"日本語\"\n")
case("bom_first_name", "\ufeffA=1\nB=2\n")

# line endings and odd whitespace
case("crlf", "A=1\r\nB=\"x\"\r\nC=3 # c\r\n")
case("cr_only", "A=1\rB=2\rC=\"x\"\r")
case("mixed_endings", "A=1\nB=2\r\nC=3\r")
case("vertical_tab_form_feed_whitespace", "A=1\x0b\nB=2\x0c\nC=\x0b3\n")
case("nbsp_after_value", "A=1\u00a0\nB=2\n")
case("nbsp_before_comment", "A=1\u00a0# c\n")
case("ideographic_space_around", "\u3000A\u3000=\u30001\n")
case("fs_separator_whitespace", "A=1\x1c\nB=2\n")
case("nel_in_value", "A=1\u00852\n")
case("line_separator_in_value", "A=1\u20282\nB=3\n")
case("tab_around_equal", "A\t=\tv\n")

# interpolation
case("interp_simple", "A=1\nB=${A}x\n")
case("interp_forward_ref_is_empty", "B=${A}x\nA=1\n")
case("interp_default_used", "B=${NOPE:-dflt}x\n")
case("interp_default_empty", "B=${NOPE:-}x\n")
case("interp_unset_no_default", "B=[${NOPE}]\n")
case("interp_os_wins_over_file", "A=file\nB=${A}\n", {"A": "os"})
case("interp_os_var", "B=${HOME}x\n", {"HOME": "/root"})
case("interp_os_empty_beats_default", "B=${E:-d}x\n", {"E": ""})
case("interp_double_quoted", 'A=1\nB="${A}-y"\n')
case("interp_single_quoted_also", "A=1\nB='${A}-y'\n")
case("interp_escaped_dollar_not_special", "A=1\nB=\\${A}\n")
case("interp_dollar_without_brace", "A=1\nB=$A\n")
case("interp_malformed", "A=1\nB=${A\nC=${}\n")
case("interp_empty_name", "B=${}x\nC=${:-d}\n")
case("interp_two_vars", "A=1\nB=2\nC=${A}${B}-${A}\n")
case("interp_chain", "A=1\nB=${A}2\nC=${B}3\n")
case("interp_bare_name_is_empty", "A\nB=[${A}]\n")
case("interp_bare_name_default_not_used", "A\nB=[${A:-d}]\n")
case("interp_after_dup", "A=1\nA=2\nB=${A}\n")
case("interp_default_with_colon", "B=${N:-a:b}\n")
case("interp_name_with_space", "B=${ A }\n")
case("interp_unquoted_comment_after", "A=1\nB=${A} # c\n")
case("interp_in_comment_ignored", "A=1 # ${B}\n")
case("interp_value_from_escape", 'A=1\nB="\\${A}"\n')

# os environment wins (setdefault)
case("os_wins", "A=file\nB=file\n", {"A": "os"})
case("os_empty_wins", "A=file\n", {"A": ""})
case("os_untouched_other", "A=file\n", {"Z": "z"})

# two files (openrouter loads ROOT/.env then cwd .env)
case("two_files_first_wins", ["A=first\nB=${A}\n", "A=second\nC=${A}${B}\n"])
case("two_files_interp_from_first", ["A=1\n", "B=${A}2\n"])
case("two_files_second_adds", ["A=1\n", "B=2\n"])
case("two_files_bare_name", ["A\n", "B=[${A}]\n"])

# the review example
case("review_example_primary", 'NVIDIA_API_KEY="nvapi-abc def" # primary\nOPENROUTER_API_KEY=sk-or-xyz\n')
case("review_example_escape", 'K="a\\nb"\n')
case("review_example_interp", "K=${HOME}x\n", {"HOME": "/root"})
case("realistic_nvidia", (
    "# NVIDIA wrapper\n"
    "NVIDIA_API_KEY=nvapi-AAAAAAAAAAAAAAAA\n"
    "NVIDIA_API_KEYS=\"nvapi-BBBB,nvapi-CCCC\"\n"
    "BEARER_TOKEN='tok-123' # rotate monthly\n"
    "export LISTEN_PORT=9101\n"
    "RATE_LIMIT_RPM=600   # per key\n"
    "LOG_FILE=${HOME}/nvidia.log\n"
), {"HOME": "/home/svc"})


def generated_cases(n=1500, seed=20261201):
    """Seeded random statements over an alphabet that exercises every branch of the grammar."""
    import random

    rng = random.Random(seed)
    atoms = ["A", "B", "K", "export", "export ", "=", " = ", "=", "'", '"', "\\", "\\n", "\\'", '\\"', " ", "  ", "\t", " #", "#",
             "# c", "${A}", "${B:-d}", "${N}", "${", "}", ":-", "$", "x", "yy", "1", "\n", "\r\n", "\r", "\u00a0", "\x0b", "é", "'k'"]
    for i in range(n):
        lines = []
        for _ in range(rng.randint(1, 4)):
            lines.append("".join(rng.choice(atoms) for _ in range(rng.randint(1, 9))))
        text = rng.choice(["\n", "\n", "\r\n"]).join(lines) + rng.choice(["", "\n"])
        env = rng.choice([{}, {}, {"A": "os-a"}, {"B": "", "N": "os-n"}])
        case("fuzz_%04d" % i, text, env)


def run_case(c, workdir):
    os.environ.clear()
    os.environ.update(c["env"])
    for i, content in enumerate(c["files"]):
        p = os.path.join(workdir, "case-%d.env" % i)
        with open(p, "w", encoding="utf-8", newline="") as f:
            f.write(content)
        load_dotenv(dotenv_path=p)
    return dict(os.environ)


def main():
    generated_cases()
    out = {
        "id": "HOT-003",
        "source": "recorded by running python-dotenv load_dotenv(path) (override=False, interpolate=True) outside the reference tree",
        "python_dotenv_version": getattr(dotenv, "__version__", None) or __import__("importlib.metadata").metadata.version("python-dotenv"),
        "cases": [],
    }
    with tempfile.TemporaryDirectory() as td:
        for c in CASES:
            try:
                res = run_case(c, td)
            except ValueError:
                # os.environ rejects the name or value (for example a quoted key containing "="): the
                # python process would crash at import. Such inputs are not vectors.
                if not c["name"].startswith("fuzz_"):
                    raise
                continue
            out["cases"].append({"name": c["name"], "files": c["files"], "env": c["env"], "result": res})
    json.dump(out, sys.stdout, indent=1, ensure_ascii=False, sort_keys=True)
    sys.stdout.write("\n")


if __name__ == "__main__":
    main()
