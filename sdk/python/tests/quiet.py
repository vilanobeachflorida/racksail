"""Keeps the warnings an add-on logs out of the tests' output, as the
TypeScript SDK's tests do.

An add-on logs every call it refuses as a warning, which tells whoever runs
it why the panel's call failed. The tests make it refuse calls on purpose
and check the answers, so those warnings would only bury what went wrong.
Its errors, such as a handler that raised, still show."""

import logging
import unittest

LOG = logging.getLogger("racksail_addon")


class Quiet(logging.Handler):
    """Shows the add-on's errors as Python shows them when nothing sets up
    logging, and drops its warnings."""

    def __init__(self):
        super().__init__(logging.ERROR)

    def emit(self, record):
        logging.lastResort.handle(record)


def quiet():
    """Keep the add-on's warnings out of the output until the tests of the
    module calling it from setUpModule are done."""
    handler = Quiet()
    LOG.addHandler(handler)
    unittest.addModuleCleanup(LOG.removeHandler, handler)
