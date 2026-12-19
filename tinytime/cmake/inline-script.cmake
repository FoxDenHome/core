# cmake -DHTML=page.html -DSCRIPT=page.js -DTAG='<script src="page.js"></script>' -DOUT=out.html -P inline-script.cmake
# Puts the script built from the page's TypeScript into the page in place of its <script src> tag.
file(READ "${HTML}" html)
file(READ "${SCRIPT}" js)
string(FIND "${html}" "${TAG}" pos)
if(pos EQUAL -1)
    message(FATAL_ERROR "${HTML} has no ${TAG}")
endif()
string(REPLACE "${TAG}" "<script>${js}</script>" html "${html}")
file(WRITE "${OUT}" "${html}")
