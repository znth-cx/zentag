# Builds the zentag TagLib shim (../shim/taglib.cpp) into taglib.wasm with wasi-sdk.
# TAGLIB_SRC must point at a TagLib source tree (normally a snapshot of ../taglib-zentag branch zentag)
# whose 3rdparty/utfcpp/source holds utfcpp. Use build.sh rather than calling this directly.
cmake_minimum_required(VERSION 3.10 FATAL_ERROR)
project(zentag_taglib_wasm C CXX)

if(NOT TAGLIB_SRC)
  message(FATAL_ERROR "set -DTAGLIB_SRC=<TagLib source tree>")
endif()
if(NOT EXISTS "${TAGLIB_SRC}/3rdparty/utfcpp/source/utf8/unchecked.h")
  message(FATAL_ERROR "utfcpp missing: ${TAGLIB_SRC}/3rdparty/utfcpp/source/utf8/unchecked.h")
endif()

set(SHIM_DIR "${CMAKE_CURRENT_SOURCE_DIR}/../shim")

set(CMAKE_BUILD_TYPE Release)
set(CMAKE_EXPORT_COMPILE_COMMANDS ON)
set(WITH_ZLIB OFF)
set(BUILD_SHARED_LIBS OFF)
set(BUILD_TESTING OFF)
set(BUILD_EXAMPLES OFF)
set(BUILD_BINDINGS OFF)
# Keep TagLib's debug() messages in release builds; zentag.cpp reports them through zt_last_error.
set(TRACE_IN_RELEASE ON CACHE BOOL "" FORCE)
# TagLib includes <utf8.h>; point it at the nothrow wrapper, since the wasm build cannot catch exceptions.
set(utf8cpp_INCLUDE_DIR "${SHIM_DIR}/utf8-nothrow" CACHE PATH "" FORCE)

add_subdirectory("${TAGLIB_SRC}" taglib-build)

# The wrapper includes <utf8/unchecked.h> from the real utfcpp. -idirafter keeps the wrapper's <utf8.h> first.
target_compile_options(tag PRIVATE "-idirafter${TAGLIB_SRC}/3rdparty/utfcpp/source")

add_executable(taglib "${SHIM_DIR}/taglib.cpp" "${SHIM_DIR}/zentag.cpp")
target_include_directories(taglib PRIVATE
  "${TAGLIB_SRC}/taglib"
  "${TAGLIB_SRC}/taglib/toolkit"
  "${TAGLIB_SRC}/taglib/mpeg"
  "${TAGLIB_SRC}/taglib/mpeg/id3v2"
  "${TAGLIB_SRC}/taglib/mpeg/id3v2/frames"
  "${TAGLIB_SRC}/taglib/mpeg/id3v1"
  "${TAGLIB_SRC}/taglib/ogg"
  "${TAGLIB_SRC}/taglib/flac"
  "${TAGLIB_SRC}/taglib/mp4"
  "${CMAKE_CURRENT_BINARY_DIR}/taglib-build"
)
set_target_properties(taglib PROPERTIES SUFFIX ".wasm")
target_compile_features(taglib PRIVATE cxx_std_17)
target_compile_options(taglib PRIVATE --target=wasm32-wasi -g0 -O2)
target_link_options(taglib PRIVATE -Wl,--allow-undefined -mexec-model=reactor)
target_link_libraries(taglib PRIVATE tag)
