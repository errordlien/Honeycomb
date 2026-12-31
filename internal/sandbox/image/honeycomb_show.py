"""Matplotlib's "screen" in the sandbox: plt.show() saves each chart as a file."""

import os

from matplotlib.backend_bases import Gcf
from matplotlib.backends.backend_agg import FigureCanvasAgg, FigureManagerBase


def show(*args, **kwargs):
    folder = os.environ.get("CHARTS", ".")
    for manager in Gcf.get_all_fig_managers():
        number = 1
        while os.path.exists(os.path.join(folder, f"chart-{number}.png")):
            number += 1
        manager.canvas.figure.savefig(os.path.join(folder, f"chart-{number}.png"), dpi=160, bbox_inches="tight")
        Gcf.destroy(manager.num)


class FigureManager(FigureManagerBase):
    @classmethod
    def pyplot_show(cls, *args, **kwargs):
        show()


class FigureCanvas(FigureCanvasAgg):
    manager_class = FigureManager
