"""Runs Python the way a notebook does: a value on the last line is printed."""

import ast
import sys
import traceback

name = sys.argv[1]
with open(name, encoding="utf-8") as f:
    source = f.read()
sys.argv = ["code.py"]
sys.path[0] = "/work"
space = {"__name__": "__main__", "__builtins__": __builtins__}
try:
    tree = ast.parse(source, "code.py")
    last = tree.body.pop() if tree.body and isinstance(tree.body[-1], ast.Expr) else None
    import linecache

    linecache.cache["code.py"] = (len(source), None, source.splitlines(True), "code.py")
    exec(compile(tree, "code.py", "exec"), space)
    if last is not None:
        value = eval(compile(ast.Expression(last.value), "code.py", "eval"), space)
        if value is not None:
            # Pandas and NumPy read better as text, like a notebook shows them.
            print(value if hasattr(value, "dtype") or hasattr(value, "dtypes") else repr(value))
    pyplot = sys.modules.get("matplotlib.pyplot")
    # A chart that was drawn and never shown or saved is still wanted.
    if pyplot and pyplot.get_fignums():
        pyplot.show()
except SystemExit:
    raise
except BaseException:
    kind, error, trace = sys.exc_info()
    # Leave out this file's own lines.
    while trace and trace.tb_frame.f_code.co_filename != "code.py":
        trace = trace.tb_next
    traceback.print_exception(kind, error, trace)
    sys.exit(1)
